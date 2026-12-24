package claude

import (
	"fmt"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/pkg/cachex"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service/claudeprobe"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const invalidSignatureRejection = "Invalid `signature` in `thinking` block"

// returnedThinking holds the thinking blocks that channels with
// claude_foreign_signature_repair returned, under both ends of the signature
// and under the text. It is apart from issuedThinkingBlocks, whose records make
// claude_signature_check reject requests.
var returnedThinking = sync.OnceValue(func() *cachex.HybridCache[issuedThinking] {
	return newClaudeCache("claude_returned_thinking:v1", cachex.JSONCodec[issuedThinking]{}, issuedThinkingTTL)
})

// returnedThinkingKeys belong to one user: another user's thinking can have the
// same text by chance.
func returnedThinkingKeys(userID int, signature, text string) []string {
	keys := signatureEnds(signature)
	if text = strings.TrimSpace(text); text != "" {
		keys = append(keys, "text\n"+text)
	}
	for i, key := range keys {
		keys[i] = common.GenerateHMAC(fmt.Sprintf("claude returned thinking\n%d\n%s", userID, key))
	}
	return keys
}

func rememberReturnedThinking(c *gin.Context, info *relaycommon.RelayInfo, signature, text string) {
	if !info.ChannelOtherSettings.ClaudeForeignSignatureRepair || signature == "" {
		return
	}
	returned := newIssuedThinking(info.UpstreamModelName, signature, text)
	for _, key := range returnedThinkingKeys(info.UserId, signature, text) {
		if err := returnedThinking().SetWithTTL(key, returned, issuedThinkingTTL); err != nil {
			logger.LogWarn(c, common.LogText("failed to save a returned Claude thinking block: %v", err))
			return
		}
	}
}

// dropForeignThinking is dropThinkingBlocks for a coding session that moved here
// from another provider, whose thinking this upstream cannot verify. It returns
// the body unchanged, so that the rejection stands, when the signature may be
// forged: the official API rejects those, and signature tests rely on it.
//
// Nothing here can verify a signature. A forged one is told from a foreign one
// by where it is found: tests change a block that this gateway returned, make a
// signature up, or send no session.
func dropForeignThinking(c *gin.Context, info *relaycommon.RelayInfo, body []byte) ([]byte, error) {
	reason := foreignThinkingRefusal(c, info, body)
	if reason != "" {
		logger.LogInfo(c, common.LogText("Claude thinking signature not repaired: %s", reason))
		return body, nil
	}
	return dropThinkingBlocks(body, "")
}

// foreignThinkingRefusal returns why the thinking of a rejected request must
// stay, and "" when another provider signed it.
func foreignThinkingRefusal(c *gin.Context, info *relaycommon.RelayInfo, body []byte) string {
	// The body can hold a session ID of the gateway's own.
	request, ok := info.Request.(*dto.ClaudeRequest)
	if !ok || requestSession(c, request) == "" {
		return "the request names no session"
	}
	if len(request.GetTools()) == 0 {
		return "the request has no tools"
	}

	type replayedBlock struct {
		signature, text string
		keys            []string
	}
	var blocks []replayedBlock
	var keys []string
	for _, message := range gjson.GetBytes(body, "messages").Array() {
		if message.Get("role").String() != "assistant" {
			continue
		}
		for _, block := range contentBlocks(message) {
			if block.Get("type").String() != "thinking" {
				continue
			}
			replayed := replayedBlock{signature: block.Get("signature").String(), text: block.Get("thinking").String()}
			replayed.keys = returnedThinkingKeys(info.UserId, replayed.signature, replayed.text)
			blocks = append(blocks, replayed)
			keys = append(keys, replayed.keys...)
		}
	}
	returned, err := returnedThinking().GetMany(keys)
	if err != nil {
		return "the returned thinking blocks could not be read"
	}

	foreign := false
	for _, block := range blocks {
		sent := newIssuedThinking("", block.signature, block.text)
		known, intact := false, false
		for _, key := range block.keys {
			record, ok := returned[key]
			if !ok {
				continue
			}
			known = true
			// A client may leave the text out, because the signature holds it.
			intact = intact || record.Signature == sent.Signature && (record.Text == sent.Text || strings.TrimSpace(block.text) == "")
		}
		if known && !intact {
			return "a thinking block was changed after the gateway returned it"
		}
		if known {
			continue
		}
		decoded := claudeprobe.DecodeSignatures(block.signature)
		if len(decoded) != 1 || decoded[0].Format != "native" {
			return "a signature does not have the structure of a Claude signature"
		}
		foreign = true
	}
	if !foreign {
		return "the gateway returned every thinking block itself"
	}
	return ""
}
