package claude

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/cachex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	issuedThinkingTTL = 24 * time.Hour

	// The ends of a shorter signature may not tell it from others.
	minCheckedSignature = 128
	signatureEndLength  = 192
)

// issuedThinking is what the gateway remembers of a thinking block it returned:
// the model, hashes of the signature and text, and an optional prefix digest.
type issuedThinking struct {
	Model     string           `json:"model"`
	Signature string           `json:"signature"`
	Text      string           `json:"text"`
	Binding   *thinkingBinding `json:"binding,omitempty"`
}

// Each block is stored under both ends of its signature. A signature that was
// changed in one place still has one end in common with the original.
var issuedThinkingBlocks = sync.OnceValue(func() *cachex.HybridCache[issuedThinking] {
	return newClaudeCache("claude_issued_thinking:v1", cachex.JSONCodec[issuedThinking]{}, issuedThinkingTTL)
})

func signatureEnds(signature string) []string {
	if len(signature) < minCheckedSignature {
		return nil
	}
	length := min(len(signature)/2, signatureEndLength)
	return []string{
		common.GenerateHMAC("claude signature start\n" + signature[:length]),
		common.GenerateHMAC("claude signature end\n" + signature[len(signature)-length:]),
	}
}

func newIssuedThinking(model, signature, text string) issuedThinking {
	return issuedThinking{
		Model:     model,
		Signature: common.GenerateHMAC("claude signature\n" + signature),
		Text:      common.GenerateHMAC("claude thinking\n" + strings.TrimSpace(text)),
	}
}

func recordIssuedThinking(c *gin.Context, model, signature, text string, binding *thinkingBinding) {
	issued := newIssuedThinking(model, signature, text)
	ends := signatureEnds(signature)
	for _, key := range ends {
		if err := issuedThinkingBlocks().SetWithTTL(key, issued, issuedThinkingTTL); err != nil {
			logger.LogWarn(c, common.LogText("failed to save an issued Claude thinking block: %v", err))
			return
		}
	}
	// Shared signature ends are only a tamper check. Keep the prefix under
	// the full signature and user/channel scope, even if another user gets
	// an identical signature from a provider cache.
	if binding != nil && len(ends) > 0 {
		issued.Binding = binding
		key := bindingKey(binding.Scope, signature)
		if err := issuedThinkingBlocks().SetWithTTL(key, issued, issuedThinkingTTL); err != nil {
			logger.LogWarn(c, common.LogText("failed to save an issued Claude thinking block: %v", err))
		}
	}
}

func bindingKey(scope, signature string) string {
	return common.GenerateHMAC("claude binding signature\n" + scope + "\n" + signature)
}

// signatureRejection checks known signatures, text, model and explicit prefix
// constraints. The upstream judges blocks this gateway has not seen.
func signatureRejection(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) string {
	model := info.UpstreamModelName
	type replayedBlock struct {
		message, block  int
		signature, text string
		ends            []string
	}
	var replayed []replayedBlock
	var keys []string
	// The provider still owns explicitly requested drop_block and the
	// client's beta default. Keep the route's pre-existing strict behavior
	// when *we* supply the beta, not when the client has chosen a policy.
	var scope string
	auto := canStartBinding(c, info, request)
	explicitError := c != nil && bindingHeader(c.Request) && request.Thinking != nil &&
		gjson.GetBytes(request.Thinking.BlockBinding, "prefix_mismatch_behavior").String() == "error"
	if auto || explicitError {
		scope = bindingScope(info)
	}
	for i, message := range request.Messages {
		blocks, _ := message.Content.([]any)
		for j, item := range blocks {
			block, _ := item.(map[string]any)
			if block["type"] == "redacted_thinking" || block["type"] == "compaction" {
				auto = false
			}
			if block["type"] != "thinking" {
				continue
			}
			signature, _ := block["signature"].(string)
			text, _ := block["thinking"].(string)
			if message.Role != "assistant" || len(signature) < minCheckedSignature {
				auto = false
			}
			if ends := signatureEnds(signature); ends != nil {
				replayed = append(replayed, replayedBlock{i, j, signature, text, ends})
				keys = append(keys, ends...)
				if scope != "" {
					keys = append(keys, bindingKey(scope, signature))
				}
			}
		}
	}

	known, err := issuedThinkingBlocks().GetMany(keys)
	if err != nil {
		logger.LogWarn(c, common.LogText("failed to read issued Claude thinking blocks: %v", err))
		return ""
	}
	// Do not mix routes for legacy, mixed or foreign signatures. A match
	// on only the start or end of a signature is never sufficient.
	if auto && len(replayed) == 0 {
		// No signature to identify the route of an existing conversation.
		auto = len(request.Messages) == 1 && request.Messages[0].Role == "user"
	}
	if auto {
		for _, block := range replayed {
			b := known[bindingKey(scope, block.signature)].Binding
			if b == nil || b.Scope != scope || !b.Beta {
				auto = false
				break
			}
		}
	}
	var prefixes []string
	if len(known) > 0 && scope != "" && (auto || explicitError) {
		prefixes = thinkingPrefixes(request)
		if len(prefixes) == 0 {
			auto = false
		}
	}
	for _, block := range replayed {
		sent := newIssuedThinking(model, block.signature, block.text)
		if scope != "" {
			if key := bindingKey(scope, block.signature); known[key].Binding != nil {
				block.ends = []string{key}
			}
		}
		for _, key := range block.ends {
			issued, ok := known[key]
			if !ok {
				continue
			}
			if strings.TrimSpace(block.text) == "" {
				// A client may leave the text out, because the signature holds it.
				sent.Text = issued.Text
			}
			var reason string
			switch {
			case sent.Signature != issued.Signature:
				reason = "the signature is not the one this block was returned with."
			case sent.Text != issued.Text:
				reason = "the thinking text is not the one this block was returned with."
			case sent.Model != issued.Model:
				reason = fmt.Sprintf("the block was made by %s and cannot be sent to %s.", issued.Model, model)
			case len(prefixes) > block.message && issued.Binding != nil && issued.Binding.Scope == scope &&
				issued.Binding.Prefix != prefixes[block.message]:
				common.SetContextKey(c, constant.ContextKeyClaudeBindingAction, "reject")
				return fmt.Sprintf("[gateway_prefix_binding_mismatch] at messages.%d.content.%d: the conversation prefix differs from the one recorded for this thinking block.", block.message, block.block)
			default:
				continue
			}
			return fmt.Sprintf("Invalid signature in thinking block [thinking_signature_modified] at messages[%d].content: messages.%d.content.%d: Invalid `signature` in `thinking` block: %s",
				block.message, block.message, block.block, reason)
		}
	}
	info.AutoClaudeBinding = auto
	return ""
}

// thinkingRecorder records the thinking blocks of a Claude stream.
type thinkingRecorder struct {
	model   string
	info    *relaycommon.RelayInfo
	beta    bool
	binding *thinkingBinding
	blocks  map[int64]*bufferedContentBlock
}

func (r *thinkingRecorder) observe(c *gin.Context, data string) {
	event := gjson.Parse(data)
	index := event.Get("index").Int()
	switch event.Get("type").String() {
	case "content_block_start":
		if block := event.Get("content_block"); block.Get("type").String() == "thinking" {
			r.blocks[index] = &bufferedContentBlock{start: block.Raw}
		}
	case "content_block_delta":
		if block := r.blocks[index]; block != nil {
			block.addDelta(event.Get("delta"))
		}
	case "content_block_stop":
		if block := r.blocks[index]; block != nil {
			delete(r.blocks, index)
			start := gjson.Parse(block.start)
			if r.binding == nil {
				r.binding = issuedPrefix(r.info, r.beta)
			}
			recordIssuedThinking(c, r.model, start.Get("signature").String()+block.signature.String(), start.Get("thinking").String()+block.thinking.String(), r.binding)
		}
	}
}
