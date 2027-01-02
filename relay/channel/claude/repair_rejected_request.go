package claude

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	// A request can hold several mistakes, and the upstream names one at a time.
	maxRequestRepairs = 3
	maxUnreadResends  = 2
	// The Claude API takes requests of up to 32 MB.
	maxInlinedSourceBytes = 32 << 20
)

// A rejectedRequestRepair fixes the mistake that the upstream's message names by
// containing rejection. repair returns the body unchanged when it finds nothing
// to fix. Without a repair, the request is sent again as it is.
type rejectedRequestRepair struct {
	rejection string
	repair    func(body []byte, message string) ([]byte, error)
}

// rejectedRequestRepairs lists what a channel with claude_request_repair fixes.
//
// Mistakes that only the client can resolve are left out: a conversation that is
// too long, an assistant prefill, an unreadable image, or a safeguards field the
// upstream does not offer. So are thinking and tool_choice settings the model
// does not have: tools that compare a channel with the official API expect those
// to be rejected. They expect it of a forged thinking signature too, so that has
// a setting of its own. Context editing the upstream does not offer is dropped:
// it only clears old context, so the request still runs as the client wrote it.
// So does one without the advisor or the progress updates that Bedrock lacks. A
// web search it lacks is left to the client, because the answer depends on it.
var rejectedRequestRepairs = []rejectedRequestRepair{
	{"blocks in the latest assistant message cannot be modified", dropThinkingBlocks},
	{"ids were found without `tool_result` blocks", addMissingToolResults},
	// Bedrock words the same rejection without the ids.
	{"tool_use block must have a corresponding tool_result block", addMissingToolResults},
	// An account pool can hide a rejection behind this answer. Only a request
	// with the mistake changes, so a pool that is busy is retried as before.
	{noAccountsRejection, joinSplitToolTurns},
	{"tool_use.input: ", repairToolInputs},
	{"must contain non-whitespace text", dropBlankText},
	{"text content blocks must be non-empty", dropBlankText},
	{"must have non-empty content", dropBlankText},
	{"cannot be set for empty text blocks", dropBlankText},
	{".input_schema", repairInputSchemas},
	{"Only HTTPS URLs are supported", useHTTPSSources},
	{"which is the maximum allowed number of output tokens", lowerMaxTokens},
	{"context_management: Extra inputs are not permitted", dropContextManagement},
	{"context_management requires the anthropic-beta header", dropContextManagement},
	{"tool type 'advisor_", dropAdvisorTool},
	{".output_config: Extra inputs are not permitted", promoteMessageEffort},
	{"thinking.adaptive.display: Input should be", hideProgressUpdates},
	{"cache_control may not be specified within `tool_result.content`", liftToolResultCacheControl},
	{"output_config.format.schema: For 'object' type, 'additionalProperties' must be explicitly set to", closeOutputSchema},
	{toolNameRejection, renameTools},
	// The upstream lost the request before running it, so nothing runs twice.
	{"Failed to read request body", nil},
}

// signatureRepairs is what a channel with claude_signature_repair fixes. One
// invalid block fails every later turn of its conversation. A redacted_thinking
// block carries its signature inside its data, so an upstream that cannot
// verify it names the data instead.
var signatureRepairs = []rejectedRequestRepair{
	{invalidSignatureRejection, dropThinkingBlocks},
	{"Invalid `data` in `redacted_thinking` block", dropThinkingBlocks},
}

// noAccountsRejection is the answer of an account pool that has no account for
// a request, or that hides the reason why Claude rejected it.
const noAccountsRejection = "No available accounts"

// prefillRejection is the Claude API's message for endsWithPrefill.
const prefillRejection = "This model does not support assistant message prefill. The conversation must end with a user message."

// repairRejectedRequest sends a request the upstream rejected with a 400 again
// after fixing the mistake the rejection names, and returns the last response.
// Only rejected requests are changed: editing one the upstream accepts would
// cost it its prompt cache and the thinking signatures bound to its history.
// upload follows the attempt that resp answers.
func (a *Adaptor) repairRejectedRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader, resp *http.Response, upload *uploadTrace) (*http.Response, error) {
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return resp, nil
	}
	var repairs []rejectedRequestRepair
	if info.ChannelOtherSettings.ClaudeRequestRepair {
		repairs = append(repairs, rejectedRequestRepairs...)
		repairs = append(repairs, rejectedRequestRepair{"URL content sources are not yet supported", func(body []byte, _ string) ([]byte, error) {
			return inlineURLSources(c, body)
		}})
	}
	if info.ChannelOtherSettings.ClaudeSignatureRepair {
		repairs = append(repairs, signatureRepairs...)
	} else if info.ChannelOtherSettings.ClaudeForeignSignatureRepair {
		repairs = append(repairs, rejectedRequestRepair{invalidSignatureRejection, func(body []byte, _ string) ([]byte, error) {
			return dropForeignThinking(c, info, body)
		}})
	}
	var body []byte
	var toolNames map[string]string
	unreadResends := 0
	for range maxRequestRepairs {
		if resp.StatusCode != http.StatusBadRequest {
			break
		}
		rejection, err := io.ReadAll(resp.Body)
		service.CloseResponseBodyGracefully(resp)
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(rejection))

		message := gjson.GetBytes(rejection, "error.message").String()
		index := slices.IndexFunc(repairs, func(candidate rejectedRequestRepair) bool {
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
		matched := repairs[index]
		// Binding controls put the caller in charge of prefix mismatches.
		// Never turn an upstream rejection into success by editing history.
		// An unchanged resend after a read error does not edit the prefix.
		if matched.repair != nil && info.GetChannelID() == aggregatedClaudeChannelID && protectsThinkingPrefix(c, resp, body) {
			return resp, nil
		}
		if matched.repair == nil {
			logger.LogWarn(c, common.LogText("Claude upstream could not read the request body: %s", upload.describe(resp)))
			if unreadResends == maxUnreadResends {
				return resp, nil
			}
			unreadResends++
		} else {
			repaired, err := matched.repair(body, message)
			if err != nil {
				logger.LogWarn(c, common.LogText("Claude request could not be repaired (%s): %s", matched.rejection, common.MaskSensitiveInfo(err.Error())))
			}
			if err != nil || bytes.Equal(repaired, body) {
				// Only the client can fix a prefill, and no account takes it,
				// so say what is wrong instead of having it retried.
				if matched.rejection == noAccountsRejection && endsWithPrefill(body) {
					logger.LogInfo(c, common.LogText("Claude upstream reported no available accounts for an assistant prefill; answering 400"))
					return resp, answerBadRequest(resp, prefillRejection)
				}
				return resp, nil
			}
			if matched.rejection == toolNameRejection {
				toolNames = upstreamToolNames(body)
			}
			body = repaired
		}
		// A body the upstream could not read goes again on a connection of its
		// own, away from the channel's shared HTTP/2 connection.
		sendSetting := info.ChannelSetting
		if matched.repair == nil {
			info.ChannelSetting.HTTPProtocol = dto.HTTPProtocolHTTP1
		}
		upload = traceUpload(c)
		resp, err = channel.DoApiRequest(a, c, info, bytes.NewReader(body))
		info.ChannelSetting = sendSetting
		if err != nil {
			return nil, err
		}
		if err = answerStreamedRejection(c, resp); err != nil {
			return nil, err
		}
		logger.LogInfo(c, common.LogText("Claude request repaired (%s) and sent again: status %d", matched.rejection, resp.StatusCode))
	}
	if err := restoreToolNames(resp, toolNames); err != nil {
		return nil, err
	}
	return resp, nil
}

// maxHeldStreamFrames bounds the pings held back while waiting for the frame
// that shows whether the upstream took the request.
const maxHeldStreamFrames = 3

// streamedRejection matches an error event's message that holds the upstream's
// own invalid_request_error as text, written with single quotes.
var streamedRejection = regexp.MustCompile(`(?s)^\{'type':\s*'error',\s*'error':\s*\{'type':\s*'invalid_request_error',\s*'message':\s*'(.*?)'\}(?:,\s*'request_id':\s*'[^']*')?\}$`)

// answerStreamedRejection turns a stream that only rejects the request into the
// 400 the rejection is. Some upstreams answer a request they reject with 200, a
// ping and an error event whose message is the invalid_request_error as text,
// which reaches the client as a server error and escapes the repairs above.
// Pings before the first other frame are held back; the official API sends
// none before message_start.
func answerStreamedRejection(c *gin.Context, resp *http.Response) error {
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return nil
	}
	upstream := resp.Body
	idleTimeout := time.Duration(constant.StreamingTimeout) * time.Second
	idle := time.AfterFunc(idleTimeout, func() { _ = upstream.Close() })
	defer idle.Stop()

	reader := bufio.NewReader(upstream)
	var held bytes.Buffer
frames:
	for range maxHeldStreamFrames {
		var data []byte
		for {
			line, err := reader.ReadSlice('\n')
			held.Write(line)
			if err != nil {
				break frames
			}
			idle.Reset(idleTimeout)
			if len(bytes.TrimSpace(line)) == 0 {
				break
			}
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = bytes.TrimSpace(value)
			}
		}
		event := gjson.ParseBytes(data)
		eventType := event.Get("type").String()
		if eventType == "" || eventType == "ping" {
			continue
		}
		if eventType != "error" {
			break
		}
		rejection := streamedRejection.FindStringSubmatch(event.Get("error.message").String())
		if rejection == nil {
			break
		}
		if err := answerBadRequest(resp, rejection[1]); err != nil {
			return err
		}
		logger.LogInfo(c, common.LogText("Claude upstream rejected the request in its stream; answering 400: %s", rejection[1]))
		return nil
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&held, reader), upstream}
	return nil
}

// answerBadRequest replaces the upstream's reply with the 400 the Claude API
// would give.
func answerBadRequest(resp *http.Response, message string) error {
	body, err := common.Marshal(struct {
		Type  string            `json:"type"`
		Error types.ClaudeError `json:"error"`
	}{"error", types.ClaudeError{Type: "invalid_request_error", Message: message}})
	if err != nil {
		return err
	}
	service.CloseResponseBodyGracefully(resp)
	resp.StatusCode = http.StatusBadRequest
	resp.Status = "400 Bad Request"
	resp.Header.Set("Content-Type", "application/json")
	resp.ContentLength = int64(len(body))
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

// uploadTrace follows how far one attempt got: whether the whole request body
// left before the upstream answered tells a body the upstream failed to read
// from one that never arrived whole.
type uploadTrace struct {
	start time.Time

	mu           sync.Mutex
	reused       bool
	written      bool
	writtenAfter time.Duration
	writeErr     error
	answerAfter  time.Duration
}

// traceUpload makes the next upstream request report to a new uploadTrace.
func traceUpload(c *gin.Context) *uploadTrace {
	upload := &uploadTrace{start: time.Now()}
	common.SetContextKey(c, constant.ContextKeyUpstreamTrace, &httptrace.ClientTrace{
		GotConn: func(conn httptrace.GotConnInfo) {
			upload.mu.Lock()
			defer upload.mu.Unlock()
			upload.reused = conn.Reused
		},
		WroteRequest: func(wrote httptrace.WroteRequestInfo) {
			upload.mu.Lock()
			defer upload.mu.Unlock()
			upload.written = true
			upload.writtenAfter = time.Since(upload.start)
			upload.writeErr = wrote.Err
		},
		GotFirstResponseByte: func() {
			upload.mu.Lock()
			defer upload.mu.Unlock()
			upload.answerAfter = time.Since(upload.start)
		},
	})
	return upload
}

// describe reports the attempt resp answers, without any request content.
func (u *uploadTrace) describe(resp *http.Response) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	declared := int64(-1)
	if resp.Request != nil {
		declared = resp.Request.ContentLength
	}
	sent := "not all sent when the answer came"
	switch {
	case u.written && u.writeErr != nil:
		sent = fmt.Sprintf("sending failed after %d ms: %v", u.writtenAfter.Milliseconds(), u.writeErr)
	case u.written:
		sent = fmt.Sprintf("all sent after %d ms", u.writtenAfter.Milliseconds())
	}
	connection := "new connection"
	if u.reused {
		connection = "reused connection"
	}
	return fmt.Sprintf("declared %d bytes, %s; answered after %d ms over %s, %s; upstream request id %q",
		declared, sent, u.answerAfter.Milliseconds(), resp.Proto, connection, resp.Header.Get("X-Request-Id"))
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

// editURLSources replaces each image and document that names its file by URL,
// including those inside tool results, with the JSON edit returns for it.
func editURLSources(body []byte, edit func(block gjson.Result, url string) (string, error)) ([]byte, error) {
	editSource := func(block gjson.Result) (string, error) {
		url := block.Get("source.url").String()
		if url == "" {
			return block.Raw, nil
		}
		return edit(block, url)
	}
	return editContentBlocks(body, func(_ string, block gjson.Result) (string, error) {
		content := block.Get("content")
		if block.Get("type").String() != "tool_result" || !content.IsArray() {
			return editSource(block)
		}
		var nested []string
		for _, item := range content.Array() {
			raw, err := editSource(item)
			if err != nil {
				return "", err
			}
			nested = append(nested, raw)
		}
		return sjson.SetRaw(block.Raw, "content", rawArray(nested))
	})
}

// useHTTPSSources asks for images and documents over https, the only scheme
// Claude fetches.
func useHTTPSSources(body []byte, _ string) ([]byte, error) {
	return editURLSources(body, func(block gjson.Result, url string) (string, error) {
		rest, insecure := strings.CutPrefix(url, "http://")
		if !insecure {
			return block.Raw, nil
		}
		return sjson.Set(block.Raw, "source.url", "https://"+rest)
	})
}

// inlineURLSources sends the files the request names by URL as base64, for an
// upstream such as Bedrock that does not fetch them.
func inlineURLSources(c *gin.Context, body []byte) ([]byte, error) {
	inlined := 0
	return editURLSources(body, func(block gjson.Result, url string) (string, error) {
		kind := block.Get("type").String()
		file, err := service.LoadFileSource(c, types.NewURLFileSource(url), "inline "+kind+" for Claude")
		if err != nil {
			return "", err
		}
		// Servers mislabel images, and Claude rejects a type the data does not have.
		mediaType := file.MimeType
		if file.ImageFormat != "" {
			mediaType = "image/" + file.ImageFormat
		}
		if kind == "image" && !strings.HasPrefix(mediaType, "image/") || kind == "document" && mediaType != "application/pdf" {
			return "", fmt.Errorf("the %s URL returned %s", kind, mediaType)
		}
		data, err := file.GetBase64Data()
		if err != nil {
			return "", err
		}
		if inlined += len(data); inlined > maxInlinedSourceBytes {
			return "", fmt.Errorf("the files named by URL exceed %d bytes", maxInlinedSourceBytes)
		}
		source, err := common.Marshal(struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		}{"base64", mediaType, data})
		if err != nil {
			return "", err
		}
		return sjson.SetRaw(block.Raw, "source", string(source))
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

// endsWithPrefill reports whether the conversation ends with an assistant
// message for the model to continue, and the model rejects that. A turn that a
// server tool or compaction paused ends with an assistant message, too, but
// may go on from there.
func endsWithPrefill(body []byte) bool {
	if !reasoning.ClaudeRejectsPrefill(gjson.GetBytes(body, "model").String()) {
		return false
	}
	for _, message := range slices.Backward(gjson.GetBytes(body, "messages").Array()) {
		role := message.Get("role").String()
		if role == "system" {
			continue
		}
		return role == "assistant" && !slices.ContainsFunc(contentBlocks(message), func(block gjson.Result) bool {
			return !slices.Contains([]string{"text", "thinking", "redacted_thinking", "tool_use"}, block.Get("type").String())
		})
	}
	return false
}

// joinSplitToolTurns puts an assistant turn that calls a tool and goes on in
// another assistant message back into one message. Some upstreams look for the
// tool results right after the message with the call. Nothing is dropped except
// blank text, which Claude rejects.
func joinSplitToolTurns(body []byte, _ string) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages").Array()
	joined := make([]string, 0, len(messages))
	changed := false
	for i := 0; i < len(messages); {
		start := i
		called, split := false, false
		var blocks []string
		for ; i < len(messages) && messages[i].Get("role").String() == "assistant"; i++ {
			split = split || called
			for _, block := range contentBlocks(messages[i]) {
				kind := block.Get("type").String()
				if kind == "text" && strings.TrimSpace(block.Get("text").String()) == "" {
					continue
				}
				called = called || kind == "tool_use"
				blocks = append(blocks, block.Raw)
			}
		}
		if !split {
			i = max(i, start+1)
			for _, message := range messages[start:i] {
				joined = append(joined, message.Raw)
			}
			continue
		}
		turn, err := sjson.SetRaw(messages[start].Raw, "content", rawArray(blocks))
		if err != nil {
			return nil, err
		}
		joined = append(joined, turn)
		changed = true
	}
	if !changed {
		return body, nil
	}
	return sjson.SetRawBytes(body, "messages", []byte(rawArray(joined)))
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

// dropContextManagement sends the request without the context editing that an
// upstream such as Bedrock rejects as an unknown field.
func dropContextManagement(body []byte, _ string) ([]byte, error) {
	return sjson.DeleteBytes(body, "context_management")
}

// dropAdvisorTool sends the request without the advisor, a second model the
// first can consult. Without it, the first model answers on its own.
func dropAdvisorTool(body []byte, _ string) ([]byte, error) {
	var tools []string
	for _, tool := range gjson.GetBytes(body, "tools").Array() {
		if !strings.HasPrefix(tool.Get("type").String(), "advisor_") {
			tools = append(tools, tool.Raw)
		}
	}
	if len(tools) == 0 {
		return sjson.DeleteBytes(body, "tools")
	}
	return sjson.SetRawBytes(body, "tools", []byte(rawArray(tools)))
}

// promoteMessageEffort sets the effort for the whole request instead of from a
// message on. The last message that sets it decides the effort of the reply.
func promoteMessageEffort(body []byte, _ string) ([]byte, error) {
	var messages []string
	effort := ""
	for _, message := range gjson.GetBytes(body, "messages").Array() {
		config := message.Get("output_config")
		if !config.Exists() {
			messages = append(messages, message.Raw)
			continue
		}
		if value := config.Get("effort").String(); value != "" {
			effort = value
		}
		// A system message without content is there only for its effort.
		if message.Get("role").String() == "system" && len(contentBlocks(message)) == 0 {
			continue
		}
		raw, err := sjson.Delete(message.Raw, "output_config")
		if err != nil {
			return nil, err
		}
		messages = append(messages, raw)
	}
	body, err := sjson.SetRawBytes(body, "messages", []byte(rawArray(messages)))
	if err != nil || effort == "" {
		return body, err
	}
	return sjson.SetBytes(body, "output_config.effort", effort)
}

// hideProgressUpdates asks for "omitted" thinking, which is "updates" without
// the model's notes between tool calls.
func hideProgressUpdates(body []byte, _ string) ([]byte, error) {
	if gjson.GetBytes(body, "thinking.display").String() != "updates" {
		return body, nil
	}
	return sjson.SetBytes(body, "thinking.display", "omitted")
}

// liftToolResultCacheControl moves a cache breakpoint from inside a tool result
// to the tool result, where the upstream takes it.
func liftToolResultCacheControl(body []byte, _ string) ([]byte, error) {
	return editContentBlocks(body, func(_ string, block gjson.Result) (string, error) {
		content := block.Get("content")
		if block.Get("type").String() != "tool_result" || !content.IsArray() {
			return block.Raw, nil
		}
		var nested []string
		breakpoint := ""
		for _, item := range content.Array() {
			raw := item.Raw
			if cacheControl := item.Get("cache_control"); cacheControl.Exists() {
				breakpoint = cacheControl.Raw
				var err error
				if raw, err = sjson.Delete(raw, "cache_control"); err != nil {
					return "", err
				}
			}
			nested = append(nested, raw)
		}
		if breakpoint == "" {
			return block.Raw, nil
		}
		raw, err := sjson.SetRaw(block.Raw, "content", rawArray(nested))
		if err != nil || block.Get("cache_control").Exists() {
			return raw, err
		}
		return sjson.SetRaw(raw, "cache_control", breakpoint)
	})
}

// closeOutputSchema closes the objects of the output schema that do not say
// whether they are open, as the official SDKs do. One the client opened stays
// open, and its rejection stands.
func closeOutputSchema(body []byte, _ string) ([]byte, error) {
	const path = "output_config.format.schema"
	return sjson.SetRawBytes(body, path, []byte(closeObjectSchemas(gjson.GetBytes(body, path), false)))
}

// closeObjectSchemas keeps the order of the members, because the model writes
// properties in that order. named tells an object that maps names to schemas
// from a schema.
func closeObjectSchemas(schema gjson.Result, named bool) string {
	if schema.IsArray() {
		var items []string
		for _, item := range schema.Array() {
			items = append(items, closeObjectSchemas(item, false))
		}
		return rawArray(items)
	}
	if !schema.IsObject() {
		return schema.Raw
	}
	var members []string
	schema.ForEach(func(key, value gjson.Result) bool {
		raw := value.Raw
		switch name := key.String(); {
		case named, slices.Contains([]string{"items", "anyOf", "allOf", "oneOf"}, name):
			raw = closeObjectSchemas(value, false)
		case slices.Contains([]string{"properties", "$defs", "definitions"}, name):
			raw = closeObjectSchemas(value, true)
		}
		members = append(members, key.Raw+":"+raw)
		return true
	})
	isObject := slices.ContainsFunc(schema.Get("type").Array(), func(kind gjson.Result) bool { return kind.String() == "object" })
	if !named && isObject && !schema.Get("additionalProperties").Exists() {
		members = append(members, `"additionalProperties":false`)
	}
	return "{" + strings.Join(members, ",") + "}"
}
