package claude

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// maxShapeMessages is how many of a conversation's last messages a request
// shape describes one by one.
const maxShapeMessages = 4

// protocolName matches the names the Claude API gives fields, types and betas.
var protocolName = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// requestShape describes how a Messages request is built, to find out why an
// upstream rejects it without saying so. It ends up in the server log, so it
// holds no text, thinking, signature, ID, tool name or tool input.
type requestShape struct {
	BodyBytes int      `json:"body_bytes"`
	Fields    []string `json:"fields"`
	Betas     []string `json:"betas,omitempty"`

	SystemBlocks  int    `json:"system_blocks"`
	BillingHeader bool   `json:"billing_header,omitempty"`
	Thinking      string `json:"thinking,omitempty"`
	Display       string `json:"display,omitempty"`
	Effort        string `json:"effort,omitempty"`
	MaxTokens     int64  `json:"max_tokens,omitempty"`

	Tools       int      `json:"tools"`
	ServerTools []string `json:"server_tools,omitempty"`
	ToolChoice  string   `json:"tool_choice,omitempty"`

	Messages int `json:"messages"`
	// LastMessages holds the last messages in order, as "role:type*count+type".
	LastMessages []string `json:"last_messages"`
	// Blocks counts the content blocks of all messages by type.
	Blocks        map[string]int `json:"blocks"`
	CacheControls int            `json:"cache_controls,omitempty"`

	// The rest counts what the Claude API is known to reject.
	EndsWithAssistant  bool `json:"ends_with_assistant,omitempty"`
	LastTurnThinking   int  `json:"last_turn_thinking,omitempty"`
	UnsignedThinking   int  `json:"unsigned_thinking,omitempty"`
	BlankTexts         int  `json:"blank_texts,omitempty"`
	EmptyMessages      int  `json:"empty_messages,omitempty"`
	UnansweredToolUses int  `json:"unanswered_tool_uses,omitempty"`
	OrphanToolResults  int  `json:"orphan_tool_results,omitempty"`
	MessageEfforts     int  `json:"message_efforts,omitempty"`
}

// shapeName keeps a value only when it can be a protocol name: clients choose
// these strings, and one that holds anything else could be content.
func shapeName(value gjson.Result) string {
	if !value.Exists() || value.Type == gjson.Null {
		return ""
	}
	if name := value.String(); value.Type == gjson.String && protocolName.MatchString(name) {
		return name
	}
	return "other"
}

func describeRequest(body []byte, header http.Header) requestShape {
	request := gjson.ParseBytes(body)
	shape := requestShape{
		BodyBytes:    len(body),
		Fields:       []string{},
		Thinking:     shapeName(request.Get("thinking.type")),
		Display:      shapeName(request.Get("thinking.display")),
		Effort:       shapeName(request.Get("output_config.effort")),
		MaxTokens:    request.Get("max_tokens").Int(),
		ToolChoice:   shapeName(request.Get("tool_choice.type")),
		LastMessages: []string{},
		Blocks:       map[string]int{},
	}
	request.ForEach(func(key, _ gjson.Result) bool {
		shape.Fields = append(shape.Fields, shapeName(key))
		return true
	})
	for beta := range strings.SplitSeq(strings.Join(header.Values("anthropic-beta"), ","), ",") {
		if beta = strings.TrimSpace(beta); protocolName.MatchString(beta) {
			shape.Betas = append(shape.Betas, beta)
		}
	}

	countCacheControl := func(block gjson.Result) {
		if block.Get("cache_control").IsObject() {
			shape.CacheControls++
		}
	}
	system := request.Get("system")
	if system.Type == gjson.String {
		shape.SystemBlocks = 1
		shape.BillingHeader = strings.HasPrefix(system.Str, "x-anthropic-billing-header")
	}
	if system.IsArray() {
		for _, block := range system.Array() {
			shape.SystemBlocks++
			countCacheControl(block)
			if strings.HasPrefix(block.Get("text").String(), "x-anthropic-billing-header") {
				shape.BillingHeader = true
			}
		}
	}
	for _, tool := range request.Get("tools").Array() {
		shape.Tools++
		countCacheControl(tool)
		if name := shapeName(tool.Get("type")); name != "" && name != "custom" {
			shape.ServerTools = append(shape.ServerTools, name)
		}
	}

	messages := request.Get("messages").Array()
	shape.Messages = len(messages)
	// The calls of one message must be answered by the next one.
	var calls map[string]bool
	for i, message := range messages {
		role := shapeName(message.Get("role"))
		content := message.Get("content")
		blocks := content.Array()
		if content.Type == gjson.String {
			blocks = []gjson.Result{gjson.Parse(`{"type":"text"}`)}
			if strings.TrimSpace(content.Str) == "" {
				shape.BlankTexts++
			}
		}
		if len(blocks) == 0 && role != "system" {
			shape.EmptyMessages++
		}
		if message.Get("output_config").Exists() {
			shape.MessageEfforts++
		}

		var order []string
		counts := map[string]int{}
		asked := map[string]bool{}
		for _, block := range blocks {
			kind := shapeName(block.Get("type"))
			if counts[kind] == 0 {
				order = append(order, kind)
			}
			counts[kind]++
			shape.Blocks[kind]++
			countCacheControl(block)
			switch kind {
			case "text":
				if text := block.Get("text"); text.Exists() && strings.TrimSpace(text.String()) == "" {
					shape.BlankTexts++
				}
			case "thinking":
				if block.Get("signature").String() == "" {
					shape.UnsignedThinking++
				}
			case "tool_use":
				asked[block.Get("id").String()] = true
			case "tool_result":
				id := block.Get("tool_use_id").String()
				if !calls[id] {
					shape.OrphanToolResults++
				}
				delete(calls, id)
				if nested := block.Get("content"); nested.IsArray() {
					for _, item := range nested.Array() {
						shape.Blocks["tool_result/"+shapeName(item.Get("type"))]++
					}
				}
			}
		}
		// A system message between two turns, such as one that sets the effort,
		// does not end a turn.
		if role != "system" {
			shape.UnansweredToolUses += len(calls)
			calls = asked
			shape.EndsWithAssistant = role == "assistant"
		}
		if role == "assistant" {
			shape.LastTurnThinking = counts["thinking"] + counts["redacted_thinking"]
		}

		if i < len(messages)-maxShapeMessages {
			continue
		}
		parts := make([]string, 0, len(order))
		for _, kind := range order {
			if counts[kind] > 1 {
				kind = fmt.Sprintf("%s*%d", kind, counts[kind])
			}
			parts = append(parts, kind)
		}
		shape.LastMessages = append(shape.LastMessages, role+":"+strings.Join(parts, "+"))
	}
	shape.UnansweredToolUses += len(calls)
	return shape
}

// logHiddenRejection records the shape of a request that an account pool
// answers with "No available accounts". Pools give this answer to requests that
// can never succeed, too, and name no reason. It only observes: resp can still
// be read afterwards, and a failure here leaves the reply as it is.
func logHiddenRejection(c *gin.Context, requestBody io.Reader, resp *http.Response) {
	if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusServiceUnavailable {
		return
	}
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return
	}
	rejection, err := io.ReadAll(resp.Body)
	service.CloseResponseBodyGracefully(resp)
	resp.Body = io.NopCloser(bytes.NewReader(rejection))
	if err != nil || !strings.HasPrefix(strings.ToLower(gjson.GetBytes(rejection, "error.message").String()), "no available accounts") {
		return
	}

	reader, err := replayable.NewReader()
	if err != nil {
		return
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		return
	}
	var header http.Header
	if resp.Request != nil {
		header = resp.Request.Header
	}
	shape, err := common.Marshal(describeRequest(body, header))
	if err != nil {
		return
	}
	logger.LogWarn(c, common.LogText("Claude upstream reported no available accounts, request shape: %s", shape))
}
