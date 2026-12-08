package claude

import (
	"bytes"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// A request can hold several mistakes, and the upstream names one at a time.
const maxRequestRepairs = 3

// A rejectedRequestRepair fixes the mistake that the upstream's message names by
// containing rejection. repair returns the body unchanged when it finds nothing
// to fix.
type rejectedRequestRepair struct {
	rejection string
	repair    func(body []byte, message string) ([]byte, error)
}

// rejectedRequestRepairs lists what a channel with claude_request_repair fixes.
//
// Mistakes that only the client can resolve are left out: a forged thinking
// signature, a conversation that is too long, an assistant prefill, an
// unreadable image, or a safeguards field the upstream does not offer.
var rejectedRequestRepairs = []rejectedRequestRepair{
	{"blocks in the latest assistant message cannot be modified", dropThinkingBlocks},
	{"ids were found without `tool_result` blocks", addMissingToolResults},
	{"tool_use.input: ", repairToolInputs},
	{"must contain non-whitespace text", dropBlankText},
	{"must have non-empty content", dropBlankText},
	{"cannot be set for empty text blocks", dropBlankText},
	{".input_schema", repairInputSchemas},
	{"Only HTTPS URLs are supported", useHTTPSSources},
	{"does not support forced tool_choice", releaseToolChoice},
	{`tool_choice: type "tool" and "any" are not supported`, releaseToolChoice},
	{"requires adaptive thinking", useAcceptedThinking},
	{`"thinking.type.`, useAcceptedThinking},
	{"adaptive thinking is not supported on this model", removeThinking},
	{"thinking.adaptive.", dropThinkingField},
	{"thinking.disabled.", dropThinkingField},
	{"which is the maximum allowed number of output tokens", lowerMaxTokens},
}

// repairRejectedRequest sends a request the upstream rejected with a 400 again
// after fixing the mistake the rejection names, and returns the last response.
// Only rejected requests are changed: editing one the upstream accepts would
// cost it its prompt cache and the thinking signatures bound to its history.
func (a *Adaptor) repairRejectedRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader, resp *http.Response) (*http.Response, error) {
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return resp, nil
	}
	var body []byte
	for range maxRequestRepairs {
		if resp.StatusCode != http.StatusBadRequest {
			return resp, nil
		}
		rejection, err := io.ReadAll(resp.Body)
		service.CloseResponseBodyGracefully(resp)
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(rejection))

		message := gjson.GetBytes(rejection, "error.message").String()
		index := slices.IndexFunc(rejectedRequestRepairs, func(candidate rejectedRequestRepair) bool {
			return strings.Contains(message, candidate.rejection)
		})
		if index < 0 {
			return resp, nil
		}
		if body == nil {
			reader, err := replayable.NewReader()
			if err != nil {
				return nil, err
			}
			body, err = io.ReadAll(reader)
			_ = reader.Close()
			if err != nil {
				return nil, err
			}
		}
		matched := rejectedRequestRepairs[index]
		repaired, err := matched.repair(body, message)
		if err != nil || bytes.Equal(repaired, body) {
			return resp, nil
		}
		body = repaired
		if resp, err = channel.DoApiRequest(a, c, info, bytes.NewReader(body)); err != nil {
			return nil, err
		}
		logger.LogInfo(c, common.LogText("Claude request repaired (%s) and sent again: status %d", matched.rejection, resp.StatusCode))
	}
	return resp, nil
}

// contentBlocks returns a message's content as blocks; text content is one.
func contentBlocks(message gjson.Result) []gjson.Result {
	content := message.Get("content")
	if content.Type == gjson.String {
		return []gjson.Result{gjson.Parse(`{"type":"text","text":` + content.Raw + `}`)}
	}
	return content.Array()
}

func rawArray(items []string) string {
	return "[" + strings.Join(items, ",") + "]"
}

// editContentBlocks replaces each content block of the user and assistant
// messages with the JSON edit returns for it, or drops it when that is empty. A
// message without content is dropped too, except for the user message to be
// answered.
func editContentBlocks(body []byte, edit func(role string, block gjson.Result) (string, error)) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages").Array()
	edited := make([]string, 0, len(messages))
	for i, message := range messages {
		role := message.Get("role").String()
		// A system message can be empty: it may only change the effort.
		if role != "user" && role != "assistant" {
			edited = append(edited, message.Raw)
			continue
		}
		original := contentBlocks(message)
		var blocks []string
		changed := len(original) == 0
		for _, block := range original {
			raw, err := edit(role, block)
			if err != nil {
				return nil, err
			}
			changed = changed || raw != block.Raw
			if raw != "" {
				blocks = append(blocks, raw)
			}
		}
		switch {
		case !changed, len(blocks) == 0 && role == "user" && i == len(messages)-1:
			edited = append(edited, message.Raw)
		case len(blocks) > 0:
			raw, err := sjson.SetRaw(message.Raw, "content", rawArray(blocks))
			if err != nil {
				return nil, err
			}
			edited = append(edited, raw)
		}
	}
	return sjson.SetRawBytes(body, "messages", []byte(rawArray(edited)))
}

// dropThinkingBlocks removes the thinking of every earlier turn. Removing only
// the block Claude names is not enough: it then rejects the next request of the
// conversation for the thinking of an earlier turn.
func dropThinkingBlocks(body []byte, _ string) ([]byte, error) {
	return editContentBlocks(body, func(role string, block gjson.Result) (string, error) {
		kind := block.Get("type").String()
		if role == "assistant" && (kind == "thinking" || kind == "redacted_thinking") {
			return "", nil
		}
		return block.Raw, nil
	})
}

func dropBlankText(body []byte, _ string) ([]byte, error) {
	return editContentBlocks(body, func(_ string, block gjson.Result) (string, error) {
		if block.Get("type").String() == "text" && strings.TrimSpace(block.Get("text").String()) == "" {
			return "", nil
		}
		return block.Raw, nil
	})
}

// repairToolInputs makes every tool_use input an object.
func repairToolInputs(body []byte, _ string) ([]byte, error) {
	return editContentBlocks(body, func(_ string, block gjson.Result) (string, error) {
		input := block.Get("input")
		if block.Get("type").String() != "tool_use" || input.IsObject() {
			return block.Raw, nil
		}
		object := "{}"
		if text := input.String(); input.Type == gjson.String && gjson.Valid(text) && gjson.Parse(text).IsObject() {
			object = text
		} else if text != "" && text != "[]" {
			object = `{"input":` + input.Raw + `}`
		}
		return sjson.SetRaw(block.Raw, "input", object)
	})
}

// useHTTPSSources asks for images and documents over https, the only scheme
// Claude fetches.
func useHTTPSSources(body []byte, _ string) ([]byte, error) {
	secure := func(block gjson.Result) (string, error) {
		rest, insecure := strings.CutPrefix(block.Get("source.url").String(), "http://")
		if !insecure {
			return block.Raw, nil
		}
		return sjson.Set(block.Raw, "source.url", "https://"+rest)
	}
	return editContentBlocks(body, func(_ string, block gjson.Result) (string, error) {
		content := block.Get("content")
		if block.Get("type").String() != "tool_result" || !content.IsArray() {
			return secure(block)
		}
		var nested []string
		for _, item := range content.Array() {
			raw, err := secure(item)
			if err != nil {
				return "", err
			}
			nested = append(nested, raw)
		}
		return sjson.SetRaw(block.Raw, "content", rawArray(nested))
	})
}

// addMissingToolResults answers every tool_use at the start of the user turn
// that follows it: with the client's result when that turn holds one, and with
// an empty result otherwise. Turns that already do so are kept as they are.
func addMissingToolResults(body []byte, _ string) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages").Array()
	repaired := make([]string, 0, len(messages))
	var calls []string
	for i := 0; i < len(messages); {
		if messages[i].Get("role").String() != "user" {
			for _, block := range contentBlocks(messages[i]) {
				if block.Get("type").String() == "tool_use" {
					calls = append(calls, block.Get("id").String())
				}
			}
			repaired = append(repaired, messages[i].Raw)
			i++
			continue
		}
		// Claude reads consecutive user messages as one turn.
		start := i
		misplaced := false
		var results, rest []string
		for ; i < len(messages) && messages[i].Get("role").String() == "user"; i++ {
			for _, block := range contentBlocks(messages[i]) {
				if block.Get("type").String() == "tool_result" {
					results = append(results, block.Raw)
					misplaced = misplaced || len(rest) > 0
					calls = slices.DeleteFunc(calls, func(id string) bool { return id == block.Get("tool_use_id").String() })
				} else {
					rest = append(rest, block.Raw)
				}
			}
		}
		if !misplaced && len(calls) == 0 {
			for _, message := range messages[start:i] {
				repaired = append(repaired, message.Raw)
			}
			continue
		}
		for _, id := range calls {
			result, err := sjson.Set(`{"type":"tool_result"}`, "tool_use_id", id)
			if err != nil {
				return nil, err
			}
			results = append(results, result)
		}
		calls = nil
		turn, err := sjson.SetRaw(messages[start].Raw, "content", rawArray(append(results, rest...)))
		if err != nil {
			return nil, err
		}
		repaired = append(repaired, turn)
	}
	return sjson.SetRawBytes(body, "messages", []byte(rawArray(repaired)))
}

// repairInputSchemas rewrites the tool schemas Claude rejects. The others keep
// their bytes, because the order of properties matters.
func repairInputSchemas(body []byte, _ string) ([]byte, error) {
	var tools []string
	for _, tool := range gjson.GetBytes(body, "tools").Array() {
		raw := tool.Raw
		if kind := tool.Get("type").String(); kind == "" || kind == "custom" {
			schema, ok := relayconvert.ClaudeInputSchema([]byte(tool.Get("input_schema").Raw))
			if ok && string(schema) != tool.Get("input_schema").Raw {
				var err error
				if raw, err = sjson.SetRaw(raw, "input_schema", string(schema)); err != nil {
					return nil, err
				}
			}
		}
		tools = append(tools, raw)
	}
	return sjson.SetRawBytes(body, "tools", []byte(rawArray(tools)))
}

// releaseToolChoice lets the model choose whether to call a tool, for models
// that cannot be forced to.
func releaseToolChoice(body []byte, _ string) ([]byte, error) {
	body, err := sjson.SetBytes(body, "tool_choice.type", "auto")
	if err != nil {
		return nil, err
	}
	return sjson.DeleteBytes(body, "tool_choice.name")
}

// useAcceptedThinking replaces a thinking mode the model does not have with
// the closest one it does.
func useAcceptedThinking(body []byte, message string) ([]byte, error) {
	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.Exists() {
		return body, nil
	}
	effort := gjson.GetBytes(body, "output_config.effort").String()
	mode, newEffort := `{"type":"adaptive"}`, effort
	switch {
	case thinking.Get("type").String() == "enabled":
		// A client that sets a budget comes from models that show thinking.
		mode = `{"type":"adaptive","display":"summarized"}`
		if thinking.Get("display").String() == "omitted" {
			mode = `{"type":"adaptive","display":"omitted"}`
		}
		if budget := thinking.Get("budget_tokens").Int(); effort == "" && budget > 0 {
			newEffort = string(reasoning.EffortFromBudget(int(budget)))
		}
	case strings.Contains(message, "or thinking.type=between_tools"):
		mode = `{"type":"between_tools"}`
		if effort == string(reasoning.EffortXHigh) || effort == string(reasoning.EffortMax) {
			newEffort = string(reasoning.EffortHigh)
		}
	case effort == "":
		// The client wants no thinking, so keep it short.
		newEffort = string(reasoning.EffortLow)
	}
	body, err := sjson.SetRawBytes(body, "thinking", []byte(mode))
	if err != nil || newEffort == effort {
		return body, err
	}
	return sjson.SetBytes(body, "output_config.effort", newEffort)
}

func removeThinking(body []byte, _ string) ([]byte, error) {
	return sjson.DeleteBytes(body, "thinking")
}

var rejectedThinkingField = regexp.MustCompile(`thinking\.\w+\.(budget_tokens|display): `)

func dropThinkingField(body []byte, message string) ([]byte, error) {
	match := rejectedThinkingField.FindStringSubmatch(message)
	if match == nil {
		return body, nil
	}
	return sjson.DeleteBytes(body, "thinking."+match[1])
}

var rejectedMaxTokens = regexp.MustCompile(`max_tokens: \d+ > (\d+)`)

func lowerMaxTokens(body []byte, message string) ([]byte, error) {
	match := rejectedMaxTokens.FindStringSubmatch(message)
	if match == nil {
		return body, nil
	}
	limit, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil || limit >= gjson.GetBytes(body, "max_tokens").Uint() {
		return body, nil
	}
	return sjson.SetBytes(body, "max_tokens", limit)
}
