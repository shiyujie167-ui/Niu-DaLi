package claude

import (
	"crypto/rand"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// safetyBlockHeader marks a refusal the gateway produced itself, so a reader
// can tell it apart from a refusal of the model or the upstream provider. A
// gateway block has no upstream request id.
const safetyBlockHeader = "X-Gateway-Safety-Block"

// safetyRefusalCategory names the stop_details category of a gateway block. It
// is deliberately not one of the model's own categories (cyber, bio, ...), so
// the block is never mistaken for a native model refusal.
const safetyRefusalCategory = "gateway_safety"

// safetyRefusalExplanation is the stop_details explanation of a gateway block.
const safetyRefusalExplanation = "This request was blocked by the gateway request-safety policy configured for this channel. It is a gateway block, not a refusal from the model or the upstream provider."

// claudeSafetyRefusal returns a refusal response the gateway makes itself when
// the request text matches a configured keyword, and nil when the channel does
// not enable the check, the body cannot be replayed, or nothing matches. A
// match is not sent upstream, so the block has no upstream cost.
func (a *Adaptor) claudeSafetyRefusal(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (*http.Response, error) {
	keywords := parseSafetyKeywords(info.ChannelOtherSettings.ClaudeSafetyRefusalKeywords)
	if len(keywords) == 0 {
		return nil, nil
	}
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return nil, nil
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
	if firstSafetyKeyword(collectClaudeRequestText(body), keywords) == "" {
		return nil, nil
	}
	logger.LogInfo(c, common.LogText("Claude request blocked by the gateway safety policy"))
	return a.newSafetyRefusalResponse(c, info), nil
}

// parseSafetyKeywords returns the lowercased, trimmed, non-empty lines of the
// keyword list.
func parseSafetyKeywords(list string) []string {
	var keywords []string
	for line := range strings.SplitSeq(list, "\n") {
		if word := strings.TrimSpace(line); word != "" {
			keywords = append(keywords, strings.ToLower(word))
		}
	}
	return keywords
}

// firstSafetyKeyword returns the first keyword that appears in text, matched
// without regard to letter case, or "".
func firstSafetyKeyword(text string, keywords []string) string {
	lowered := strings.ToLower(text)
	for _, keyword := range keywords {
		if strings.Contains(lowered, keyword) {
			return keyword
		}
	}
	return ""
}

// collectClaudeRequestText returns the text of a Claude Messages request body:
// the system prompt and every message's text, including the names and inputs
// of tool calls and the text of tool results.
func collectClaudeRequestText(body []byte) string {
	var builder strings.Builder
	collectClaudeContent(&builder, gjson.GetBytes(body, "system"))
	for _, message := range gjson.GetBytes(body, "messages").Array() {
		collectClaudeContent(&builder, message.Get("content"))
	}
	return builder.String()
}

// collectClaudeContent appends the text of a Claude content value, which is a
// string or an array of content blocks.
func collectClaudeContent(builder *strings.Builder, content gjson.Result) {
	if content.Type == gjson.String {
		builder.WriteString(content.String())
		builder.WriteByte('\n')
		return
	}
	for _, block := range content.Array() {
		switch block.Get("type").String() {
		case "text":
			builder.WriteString(block.Get("text").String())
		case "tool_use":
			builder.WriteString(block.Get("name").String())
			builder.WriteByte('\n')
			builder.WriteString(block.Get("input").Raw)
		case "tool_result":
			collectClaudeContent(builder, block.Get("content"))
		case "document":
			if block.Get("source.type").String() == "text" {
				builder.WriteString(block.Get("source.data").String())
			} else {
				collectClaudeContent(builder, block.Get("source.content"))
			}
		}
		builder.WriteByte('\n')
	}
}

// newSafetyRefusalResponse builds the refusal response, as a stream when the
// client asked for one. The body carries empty content, stop_reason refusal
// and a labeled stop_details; usage is zero, so the block is billed as the
// model's refusals are: nothing before output.
func (a *Adaptor) newSafetyRefusalResponse(c *gin.Context, info *relaycommon.RelayInfo) *http.Response {
	model := info.UpstreamModelName
	if model == "" {
		model = info.OriginModelName
	}
	id := "msg_gwblock_" + strings.ToLower(rand.Text())[:16]
	header := http.Header{}
	header.Set(safetyBlockHeader, "1")
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     header,
		Request:    c.Request,
	}
	if info.IsStream {
		header.Set("Content-Type", "text/event-stream")
		resp.Body = io.NopCloser(strings.NewReader(safetyRefusalStream(id, model)))
		return resp
	}
	header.Set("Content-Type", "application/json")
	body := safetyRefusalJSON(id, model)
	resp.Body = io.NopCloser(strings.NewReader(body))
	resp.ContentLength = int64(len(body))
	return resp
}

// safetyRefusalMessage is the message_start / non-stream message shape of a
// gateway refusal, without stop fields.
func safetyRefusalMessage(id, model string) string {
	message := map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       []any{},
		"stop_reason":   nil,
		"stop_sequence": nil,
		"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
	}
	encoded, _ := common.Marshal(message)
	return string(encoded)
}

// safetyRefusalStopDetails is the stop_details object of a gateway refusal.
func safetyRefusalStopDetails() map[string]any {
	return map[string]any{
		"type":        "refusal",
		"category":    safetyRefusalCategory,
		"explanation": safetyRefusalExplanation,
	}
}

// safetyRefusalJSON is the non-stream refusal body.
func safetyRefusalJSON(id, model string) string {
	message := map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       []any{},
		"stop_reason":   "refusal",
		"stop_details":  safetyRefusalStopDetails(),
		"stop_sequence": nil,
		"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
	}
	encoded, _ := common.Marshal(message)
	return string(encoded)
}

// safetyRefusalStream is the SSE form of the refusal: message_start, a
// message_delta that carries the refusal, and message_stop.
func safetyRefusalStream(id, model string) string {
	delta := map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   "refusal",
			"stop_details":  safetyRefusalStopDetails(),
			"stop_sequence": nil,
		},
		"usage": map[string]any{"output_tokens": 0},
	}
	deltaJSON, _ := common.Marshal(delta)
	var builder strings.Builder
	builder.WriteString("event: message_start\ndata: {\"type\":\"message_start\",\"message\":")
	builder.WriteString(safetyRefusalMessage(id, model))
	builder.WriteString("}\n\n")
	builder.WriteString("event: message_delta\ndata: ")
	builder.Write(deltaJSON)
	builder.WriteString("\n\n")
	builder.WriteString("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	return builder.String()
}
