package claude

import (
	"context"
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
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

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
	Model     string `json:"model"`
	Signature string `json:"signature"`
	Text      string `json:"text"`
	Origin    string `json:"origin,omitempty"`
	// Issuer is a digest of the token the block was returned to. Records
	// written before it existed have none.
	Issuer  string           `json:"issuer,omitempty"`
	Binding *thinkingBinding `json:"binding,omitempty"`
}

// Each block is stored under both ends of its signature. A signature that was
// changed in one place still has one end in common with the original.
var issuedThinkingBlocks = sync.OnceValue(func() *cachex.HybridCache[issuedThinking] {
	return newClaudeCache("claude_issued_thinking:v1", cachex.JSONCodec[issuedThinking]{}, issuedThinkingTTL)
})

// Keep route evidence separate from the shared legacy indexes. The
// canary's session and full-signature records must not evict control entries.
var claudeHistoryRecords = sync.OnceValue(func() *cachex.HybridCache[issuedThinking] {
	return newClaudeCache("claude_transport_history:v1", cachex.JSONCodec[issuedThinking]{}, issuedThinkingTTL)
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

// thinkingIssuer names the token a block is returned to. Some providers return
// one signature with different thinking text to different tokens, so on a
// strict route a shared record proves an edit only for the token it names.
func thinkingIssuer(c *gin.Context) string {
	token := 0
	if c != nil {
		token = common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	}
	if token <= 0 {
		return ""
	}
	return common.GenerateHMAC(fmt.Sprintf("claude thinking issuer v1\n%d", token))
}

func newIssuedThinking(model, signature, text string) issuedThinking {
	return issuedThinking{
		Model:     model,
		Signature: common.GenerateHMAC("claude signature\n" + signature),
		Text:      common.GenerateHMAC("claude thinking\n" + strings.TrimSpace(text)),
	}
}

const historyRouteMismatch = "[conversation_route_conflict] This conversation cannot continue on the selected route. Start a new conversation."

// Session names and signatures are distinct indexes. Neither the session
// name nor any raw transport credential or signature is written to the cache.
func historyKey(scope, kind, value string) string {
	return common.GenerateHMAC("claude route v1\n" + scope + "\n" + kind + "\n" + value)
}

// A read followed by a separate write loses the first issuer when two
// nodes warm up the same session concurrently. Preserve conflicts until TTL.
const rememberRouteScript = `
local prior = redis.call("GET", KEYS[1])
local nextValue = ARGV[1]
if prior then
  local ok, old = pcall(cjson.decode, prior)
  if not ok or type(old) ~= "table" or old.origin ~= ARGV[2] then
    nextValue = '{"origin":"mixed"}'
  end
end
return redis.call("SET", KEYS[1], nextValue, "PX", ARGV[3])
`

// Only used by the process-local cache, never held during network I/O.
var historyWriteMu sync.Mutex

// Never replace evidence of a different route with the latest observation.
// Mixed histories remain blocked even if a subsequent response was cached.
func rememberRoute(c *gin.Context, key string, record issuedThinking) {
	cache := claudeHistoryRecords()
	if common.RedisEnabled && common.RDB != nil {
		body, err := common.Marshal(record)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err = common.RDB.Eval(ctx, rememberRouteScript, []string{cache.FullKey(key)}, body, record.Origin, issuedThinkingTTL.Milliseconds()).Err()
		}
		if err != nil {
			logger.LogWarn(c, common.LogText("Claude route storage failed"))
		}
		return
	}
	historyWriteMu.Lock()
	defer historyWriteMu.Unlock()
	prior, found, err := cache.Get(key)
	if err != nil {
		logger.LogWarn(c, common.LogText("Claude route lookup failed"))
		return
	}
	if found && prior.Origin != record.Origin {
		record.Origin = "mixed"
	}
	if err := cache.SetWithTTL(key, record, issuedThinkingTTL); err != nil {
		logger.LogWarn(c, common.LogText("Claude route storage failed"))
	}
}

// Record the actual hop before emitting the first response bytes.
func rememberClaudeSession(c *gin.Context, info *relaycommon.RelayInfo) {
	request, ok := info.Request.(*dto.ClaudeRequest)
	if !ok || request == nil || c == nil || c.Request == nil || info.RelayFormat != types.RelayFormatClaude {
		return
	}
	scope, origin := service.ClaudeHistoryRoute(c)
	if scope == "" || origin == "" {
		return
	}
	session := requestSession(c, request)
	if session == "" {
		return
	}
	rememberRoute(c, historyKey(scope, "session", session), issuedThinking{Origin: origin})
}

// Even a previous route with its optional tamper check disabled needs
// origin evidence for enrollment. Never populate the legacy end indexes
// for such a route, or the control token's behavior would change.
func trackThinking(c *gin.Context, info *relaycommon.RelayInfo) bool {
	if info.ChannelOtherSettings.ClaudeSignatureCheck || info.ChannelOtherSettings.ClaudeForeignSignatureRepair ||
		common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		return true
	}
	scope, origin := service.ClaudeHistoryRoute(c)
	return scope != "" && origin != ""
}

func recordThinking(c *gin.Context, model, signature, text string, binding *thinkingBinding, check bool) {
	issued := newIssuedThinking(model, signature, text)
	issued.Issuer = thinkingIssuer(c)
	// The exact token-scoped index survives a collision at either or both ends.
	if scope, origin := service.ClaudeHistoryRoute(c); scope != "" && origin != "" && signature != "" {
		exact := issued
		exact.Origin = origin
		rememberRoute(c, historyKey(scope, "signature", signature), exact)
	}
	if !check && !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		return
	}
	ends := signatureEnds(signature)
	for _, key := range ends {
		if err := issuedThinkingBlocks().SetWithTTL(claudeCheckKey(c, key), issued, issuedThinkingTTL); err != nil {
			logger.LogWarn(c, common.LogText("failed to save an issued Claude thinking block: %v", err))
			return
		}
	}
	// Shared signature ends are only a tamper check. Keep the prefix under
	// the full signature and user/channel scope, even if another user gets
	// an identical signature from a provider cache.
	if binding != nil && len(ends) > 0 && (c == nil || !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude)) {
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
		exact           string
	}
	var replayed []replayedBlock
	var keys []string
	// The provider still owns explicitly requested drop_block and the
	// client's beta default. Keep the route's pre-existing strict behavior
	// when *we* supply the beta, not when the client has chosen a policy.
	var scope string
	// A fixed upstream judges model changes and explicit prefix policies on
	// the original wire input. Still reject a known altered signature or text.
	fixed := c != nil && common.GetContextKeyBool(c, constant.ContextKeyStrictClaude)
	var historyScope, origin, sessionKey string
	var historyKeys []string
	hasAssistant := false
	if fixed {
		historyScope, origin = service.ClaudeHistoryRoute(c)
		if historyScope != "" {
			if origin == "" {
				return historyRouteMismatch
			}
			if session := requestSession(c, request); session != "" {
				sessionKey = historyKey(historyScope, "session", session)
				historyKeys = append(historyKeys, sessionKey)
			}
		}
	}
	auto := !fixed && canStartBinding(c, info, request)
	explicitError := !fixed && c != nil && bindingHeader(c.Request) && request.Thinking != nil &&
		gjson.GetBytes(request.Thinking.BlockBinding, "prefix_mismatch_behavior").String() == "error"
	if auto || explicitError {
		scope = bindingScope(info)
	}
	for i, message := range request.Messages {
		hasAssistant = hasAssistant || message.Role == "assistant"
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
			if ends := signatureEnds(signature); ends != nil || (historyScope != "" && signature != "") {
				block := replayedBlock{message: i, block: j, signature: signature, text: text, ends: ends}
				if historyScope != "" {
					block.exact = historyKey(historyScope, "signature", signature)
					historyKeys = append(historyKeys, block.exact)
				}
				replayed = append(replayed, block)
				keys = append(keys, ends...)
				if fixed {
					for _, end := range ends {
						keys = append(keys, claudeCheckKey(c, end))
					}
				}
				if scope != "" {
					keys = append(keys, bindingKey(scope, signature))
				}
			}
		}
	}

	known, err := issuedThinkingBlocks().GetMany(keys)
	if err != nil {
		logger.LogWarn(c, common.LogText("failed to read issued Claude thinking blocks: %v", err))
		if fixed && (hasAssistant || sessionKey != "") {
			return historyRouteMismatch
		}
		return ""
	}
	var history map[string]issuedThinking
	if len(historyKeys) != 0 {
		history, err = claudeHistoryRecords().GetMany(historyKeys)
		if err != nil {
			logger.LogWarn(c, common.LogText("Claude transport history unavailable"))
			return historyRouteMismatch
		}
		// Only a record of another or mixed route rejects a conversation. A
		// session this route has no record of, new here or expired, is
		// adopted: the fixed provider judges its foreign blocks, and the
		// session is pinned here once that provider answers.
		if prior, ok := history[sessionKey]; sessionKey != "" && ok && prior.Origin != origin {
			return historyRouteMismatch
		}
		for _, block := range replayed {
			if prior, ok := history[block.exact]; ok && prior.Origin != origin {
				return historyRouteMismatch
			}
		}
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
	var issuer string
	if fixed {
		issuer = thinkingIssuer(c)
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
		if fixed {
			var candidates []string
			if record, ok := history[block.exact]; ok {
				known[block.exact] = record
				candidates = []string{block.exact}
			} else {
				// Before the full index existed an intact signature might
				// survive under just one end. Prefer that exact digest over
				// an unrelated newer block sharing the other end. A shared
				// record counts only if it was returned to this token, for
				// example before the token's enrollment.
				for _, end := range block.ends {
					scoped := claudeCheckKey(c, end)
					if known[scoped].Signature == sent.Signature {
						candidates = []string{scoped}
						break
					}
					if shared := known[end]; shared.Signature == sent.Signature && issuer != "" && shared.Issuer == issuer {
						candidates = []string{end}
						break
					}
					// A different token's partial match cannot establish
					// tampering. Only this token's markers may reject edits.
					candidates = append(candidates, scoped)
				}
			}
			block.ends = candidates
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
			case !fixed && sent.Model != issued.Model:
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
			signature := start.Get("signature").String() + block.signature.String()
			text := start.Get("thinking").String() + block.thinking.String()
			recordThinking(c, r.model, signature, text, r.binding, r.info.ChannelOtherSettings.ClaudeSignatureCheck)
			rememberReturnedThinking(c, r.info, signature, text)
		}
	}
}
