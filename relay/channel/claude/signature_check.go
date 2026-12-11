package claude

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/cachex"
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
// the model, and hashes of the signature and of the thinking text.
type issuedThinking struct {
	Model     string `json:"model"`
	Signature string `json:"signature"`
	Text      string `json:"text"`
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

func recordIssuedThinking(c *gin.Context, model, signature, text string) {
	issued := newIssuedThinking(model, signature, text)
	for _, key := range signatureEnds(signature) {
		if err := issuedThinkingBlocks().SetWithTTL(key, issued, issuedThinkingTTL); err != nil {
			logger.LogWarn(c, common.LogText("failed to save an issued Claude thinking block: %v", err))
			return
		}
	}
}

// signatureRejection returns the message for a request that replays a thinking
// block this gateway returned, but with another signature, text or model, and
// "" for every other request. The upstream judges signatures the gateway does
// not know, such as those of another provider.
func signatureRejection(c *gin.Context, model string, request *dto.ClaudeRequest) string {
	type replayedBlock struct {
		message, block  int
		signature, text string
		ends            []string
	}
	var replayed []replayedBlock
	var keys []string
	for i, message := range request.Messages {
		blocks, _ := message.Content.([]any)
		for j, item := range blocks {
			block, _ := item.(map[string]any)
			if block["type"] != "thinking" {
				continue
			}
			signature, _ := block["signature"].(string)
			text, _ := block["thinking"].(string)
			if ends := signatureEnds(signature); ends != nil {
				replayed = append(replayed, replayedBlock{i, j, signature, text, ends})
				keys = append(keys, ends...)
			}
		}
	}

	known, err := issuedThinkingBlocks().GetMany(keys)
	if err != nil {
		logger.LogWarn(c, common.LogText("failed to read issued Claude thinking blocks: %v", err))
		return ""
	}
	for _, block := range replayed {
		sent := newIssuedThinking(model, block.signature, block.text)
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
			default:
				continue
			}
			return fmt.Sprintf("Invalid signature in thinking block [thinking_signature_modified] at messages[%d].content: messages.%d.content.%d: Invalid `signature` in `thinking` block: %s",
				block.message, block.message, block.block, reason)
		}
	}
	return ""
}

// thinkingRecorder records the thinking blocks of a Claude stream.
type thinkingRecorder struct {
	model  string
	blocks map[int64]*bufferedContentBlock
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
			recordIssuedThinking(c, r.model, start.Get("signature").String()+block.signature.String(), start.Get("thinking").String()+block.thinking.String())
		}
	}
}
