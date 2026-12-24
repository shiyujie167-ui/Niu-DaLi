package claude

import (
	"bytes"
	"fmt"
	"io"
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

// rejectedThinking holds the foreignThinking keys of the histories that a
// channel rejected and dropForeignThinking repaired.
var rejectedThinking = sync.OnceValue(func() *cachex.HybridCache[string] {
	return newClaudeCache("claude_rejected_thinking:v1", cachex.StringCodec{}, issuedThinkingTTL)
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
	keys, refusal := foreignThinking(c, info, body)
	if refusal != "" {
		logger.LogInfo(c, common.LogText("Claude thinking signature not repaired: %s", refusal))
		return body, nil
	}
	if err := rejectedThinking().SetWithTTL(keys[len(keys)-1], "1", issuedThinkingTTL); err != nil {
		logger.LogWarn(c, common.LogText("failed to save a rejected Claude thinking block: %v", err))
	}
	return dropThinkingBlocks(body, "")
}

// dropRejectedThinking does what dropForeignThinking does, but before the
// request goes out. The client never sees the rejection, so it sends the same
// thinking back every turn, and each turn would be rejected first. A history
// that this channel has not rejected yet goes out as it is.
func dropRejectedThinking(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (io.Reader, error) {
	replayable, ok := requestBody.(common.ReplayableBody)
	// The aggregated channel edits a signed history only after a rejection that
	// shows the caller set no binding controls.
	if !ok || info.GetChannelID() == aggregatedClaudeChannelID {
		return requestBody, nil
	}
	reader, err := replayable.NewReader()
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		return nil, err
	}
	keys, refusal := foreignThinking(c, info, body)
	if refusal != "" {
		return requestBody, nil
	}
	rejected, err := rejectedThinking().GetMany(keys)
	if err != nil {
		logger.LogWarn(c, common.LogText("failed to read rejected Claude thinking blocks: %v", err))
	}
	if len(rejected) == 0 {
		return requestBody, nil
	}
	if body, err = dropThinkingBlocks(body, ""); err != nil {
		return nil, err
	}
	logger.LogInfo(c, common.LogText("Claude thinking that this channel rejected in an earlier turn was dropped before sending"))
	return inMemoryBody{Reader: bytes.NewReader(body), data: body}, nil
}

// inMemoryBody is a common.ReplayableBody that holds no storage to close.
type inMemoryBody struct {
	*bytes.Reader
	data []byte
}

func (b inMemoryBody) NewReader() (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b.data)), nil
}

// foreignThinking returns one key for each thinking block that another provider
// signed, or why the thinking of the request must stay. A key stands for its
// block and all foreign ones before it: a history that starts with a rejected
// one is rejected too, while one of its later blocks alone may be valid.
func foreignThinking(c *gin.Context, info *relaycommon.RelayInfo, body []byte) (foreign []string, refusal string) {
	// The body can hold a session ID of the gateway's own.
	request, ok := info.Request.(*dto.ClaudeRequest)
	if !ok || requestSession(c, request) == "" {
		return nil, "the request names no session"
	}
	if len(request.GetTools()) == 0 {
		return nil, "the request has no tools"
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
		return nil, "the returned thinking blocks could not be read"
	}

	history := fmt.Sprintf("claude rejected thinking\n%d\n%d\n%s", info.UserId, info.GetChannelID(), info.UpstreamModelName)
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
			return nil, "a thinking block was changed after the gateway returned it"
		}
		if known {
			continue
		}
		decoded := claudeprobe.DecodeSignatures(block.signature)
		if len(decoded) != 1 || decoded[0].Format != "native" {
			return nil, "a signature does not have the structure of a Claude signature"
		}
		history = common.GenerateHMAC(history + "\n" + sent.Signature + "\n" + sent.Text)
		foreign = append(foreign, history)
	}
	if len(foreign) == 0 {
		return nil, "the gateway returned every thinking block itself"
	}
	return foreign, ""
}
