package openai

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	invalidEncryptedContent = "invalid_encrypted_content"
	// The first resend drops the reasoning of earlier turns, the second the
	// compacted history the request may still carry.
	maxReasoningRepairs = 2
	// maxHeldResponsesFrames bounds the frames held back while waiting for the
	// first event that is not an account pool's own.
	maxHeldResponsesFrames = 8
	// maxLoggedItemShapes and maxLoggedShapeLength bound the item shapes logged
	// when the repair finds nothing more to drop.
	maxLoggedItemShapes  = 12
	maxLoggedShapeLength = 600
)

var (
	// rejectedItemID finds the input item an upstream rejection names, as in
	// "The encrypted content for item amsg_... could not be verified".
	rejectedItemID = regexp.MustCompile(`\bitem ([A-Za-z0-9_-]+)`)
	// shapeName matches the keys, types and roles an item shape shows as they
	// are; anything else could be content.
	shapeName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,40}$`)
	// shapeLengths finds the lengths in an item shape, which items of one
	// structure do not share.
	shapeLengths = regexp.MustCompile(`(str|\[)[0-9]+`)
)

// doResponsesRequest sends a Responses request. On a channel with
// reasoning_repair, a request the upstream rejects because it cannot verify
// the encrypted reasoning in its history goes again without it.
//
// Clients such as Codex keep no conversation on the server: each turn sends
// the reasoning of the earlier turns back, encrypted by the account that
// produced it. Only that account can read it, so a conversation that moved to
// another account, inside an account pool or between channels, is rejected on
// every later turn. Without that reasoning the model still sees every message
// and tool result of the conversation.
func doResponsesRequest(a channel.Adaptor, c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (*http.Response, error) {
	resp, err := channel.DoApiRequest(a, c, info, requestBody)
	if err != nil || !info.ChannelOtherSettings.ReasoningRepair ||
		model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		return resp, err
	}
	replayable, ok := requestBody.(common.ReplayableBody)
	if !ok {
		return resp, nil
	}
	var body []byte
	for repairs := 0; ; repairs++ {
		if err = answerStreamedResponsesRejection(c, resp); err != nil {
			return nil, err
		}
		if repairs == maxReasoningRepairs || resp.StatusCode != http.StatusBadRequest {
			return resp, nil
		}
		rejection, err := io.ReadAll(resp.Body)
		service.CloseResponseBodyGracefully(resp)
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(rejection))
		if gjson.GetBytes(rejection, "error.code").String() != invalidEncryptedContent {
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
		repaired, err := dropEncryptedItems(body)
		if err != nil || bytes.Equal(repaired, body) {
			logger.LogInfo(c, common.LogText("Responses repair found nothing more to drop: %s", describeEncryptedInput(body, gjson.GetBytes(rejection, "error.message").String())))
			return resp, nil
		}
		body = repaired
		resp, err = channel.DoApiRequest(a, c, info, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		logger.LogInfo(c, common.LogText("Responses request sent again without the encrypted reasoning the upstream could not verify: status %d", resp.StatusCode))
	}
}

// dropEncryptedItems removes one layer of the encrypted input the upstream
// could not verify: the reasoning items, or when the request holds none, the
// other items that carry encrypted content, such as a compacted history. It
// cannot tell which account produced an item, so it removes them all, the way
// Claude's thinking is dropped for an invalid signature.
func dropEncryptedItems(body []byte) ([]byte, error) {
	input := gjson.GetBytes(body, "input")
	if !input.IsArray() {
		return body, nil
	}
	items := input.Array()
	kept := make([]string, 0, len(items))
	for _, item := range items {
		if item.Get("type").String() != "reasoning" {
			kept = append(kept, item.Raw)
		}
	}
	if len(kept) == len(items) {
		kept = kept[:0]
		for _, item := range items {
			if !item.Get("encrypted_content").Exists() {
				kept = append(kept, item.Raw)
			}
		}
	}
	if len(kept) == len(items) {
		return body, nil
	}
	return sjson.SetRawBytes(body, "input", []byte("["+strings.Join(kept, ",")+"]"))
}

// answerStreamedResponsesRejection turns a Responses stream that only rejects
// the request into the 400 the rejection is. A Codex account pool answers with
// 200, response.created and response.in_progress (or its own codex.* events),
// and then an error or response.failed event, which the relay would log as a
// success without usage, out of reach of the repair above and of the error
// logs. Events before the first one that is neither such an opening event nor
// a failure are held back. A stream that ends among them without a rejection
// the relay recognizes is logged with its event types and error codes.
func answerStreamedResponsesRejection(c *gin.Context, resp *http.Response) error {
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return nil
	}
	upstream := resp.Body
	idleTimeout := time.Duration(constant.StreamingTimeout) * time.Second
	idle := time.AfterFunc(idleTimeout, func() { _ = upstream.Close() })
	defer idle.Stop()

	reader := bufio.NewReader(upstream)
	var held bytes.Buffer
	var seen []string
frames:
	for range maxHeldResponsesFrames {
		var name, data []byte
		for {
			line, err := readHeldLine(reader, &held)
			if err != nil {
				if len(seen) > 0 {
					logger.LogInfo(c, common.LogText("Responses stream ended before any output with no rejection the relay recognizes: %s", strings.Join(seen, ", ")))
				}
				break frames
			}
			idle.Reset(idleTimeout)
			if len(bytes.TrimSpace(line)) == 0 {
				break
			}
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				data = bytes.Clone(bytes.TrimSpace(value))
			} else if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
				name = bytes.Clone(bytes.TrimSpace(value))
			}
		}
		event := gjson.ParseBytes(data)
		eventType := event.Get("type").String()
		if eventType == "" {
			eventType = string(name)
		}
		rejection, failed := responsesStreamFailure(eventType, event)
		code := rejection.Get("code").String()
		if failed {
			seen = append(seen, eventType+"("+code+")")
		} else if eventType != "" {
			seen = append(seen, eventType)
		}
		if isResponsesOpeningEvent(eventType) {
			continue
		}
		if !failed {
			break
		}
		if rejection.Get("type").String() != "invalid_request_error" && event.Get("status").Int() != http.StatusBadRequest && code != invalidEncryptedContent {
			logger.LogInfo(c, common.LogText("Responses stream failed before any output; passing it on: %s", strings.Join(seen, ", ")))
			break
		}
		body, err := common.Marshal(struct {
			Error types.OpenAIError `json:"error"`
		}{types.OpenAIError{Message: rejection.Get("message").String(), Type: "invalid_request_error", Param: rejection.Get("param").String(), Code: code}})
		if err != nil {
			return err
		}
		service.CloseResponseBodyGracefully(resp)
		resp.StatusCode = http.StatusBadRequest
		resp.Status = "400 Bad Request"
		resp.Header.Set("Content-Type", "application/json")
		resp.ContentLength = int64(len(body))
		resp.Body = io.NopCloser(bytes.NewReader(body))
		logger.LogInfo(c, common.LogText("Responses upstream rejected the request in its stream; answering 400: %s", code))
		return nil
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&held, reader), upstream}
	return nil
}

// readHeldLine reads one line of the stream into held and returns it. A line
// can outgrow the reader's buffer: response.created repeats the request's
// instructions, which run to tens of kilobytes for Codex.
func readHeldLine(reader *bufio.Reader, held *bytes.Buffer) ([]byte, error) {
	start := held.Len()
	for {
		part, err := reader.ReadSlice('\n')
		held.Write(part)
		if err != bufio.ErrBufferFull {
			return held.Bytes()[start:], err
		}
	}
}

// isResponsesOpeningEvent reports whether a Responses stream event comes
// before any output: the response's creation and progress, metadata, an
// account pool's own codex.* events, and frames without a type. A frame's
// type is the type of its data, or else the name of its SSE event.
func isResponsesOpeningEvent(eventType string) bool {
	switch eventType {
	case "", "response.created", "response.in_progress", "response.metadata":
		return true
	}
	return strings.HasPrefix(eventType, "codex.")
}

// responsesStreamFailure returns the error a Responses stream event fails the
// response with. Account pools nest the upstream's error and its status in an
// error event; the Responses API itself puts code and message on the error
// event, or the error on the response of a response.failed event.
func responsesStreamFailure(eventType string, event gjson.Result) (gjson.Result, bool) {
	switch eventType {
	case "error":
		if rejection := event.Get("error"); rejection.IsObject() {
			return rejection, true
		}
		return event, true
	case "response.failed":
		return event.Get("response.error"), true
	}
	return gjson.Result{}, false
}

// describeEncryptedInput describes, without their content, the input of a
// request the upstream still rejects for encrypted content after the repair
// dropped all it knows: the rejection, how many items of each type the input
// holds, and the shapes of its items. Codex keeps encrypted content in more
// places than reasoning, and the shapes show where. Shapes are picked in turn:
// the item the rejection names, the first item of each type, items whose
// shape mentions encryption, then any other structure, one item per structure.
func describeEncryptedInput(body []byte, rejection string) string {
	if len(rejection) > 300 {
		rejection = rejection[:300]
	}
	items := gjson.GetBytes(body, "input").Array()
	named := ""
	if match := rejectedItemID.FindStringSubmatch(rejection); match != nil {
		named = match[1]
	}
	kinds := make([]string, len(items))
	shapes := make([]string, len(items))
	counts := map[string]int{}
	var order []string
	for i, item := range items {
		kind := shapeValue(item.Get("type"))
		if role := item.Get("role"); role.Exists() {
			kind += "/" + shapeValue(role)
		}
		if counts[kind] == 0 {
			order = append(order, kind)
		}
		counts[kind]++
		kinds[i] = kind
		shapes[i] = itemShape(item)
	}
	var picked []string
	structures := map[string]bool{}
	pick := func(i int, label string) {
		structure := shapeLengths.ReplaceAllString(shapes[i], "")
		if structures[structure] || len(picked) == maxLoggedItemShapes {
			return
		}
		structures[structure] = true
		shape := shapes[i]
		if len(shape) > maxLoggedShapeLength {
			shape = shape[:maxLoggedShapeLength] + "..."
		}
		picked = append(picked, label+shape)
	}
	for i, item := range items {
		if named != "" && item.Get("id").String() == named {
			pick(i, "named ")
		}
	}
	firstOfKind := map[string]bool{}
	for i := range items {
		if !firstOfKind[kinds[i]] {
			firstOfKind[kinds[i]] = true
			pick(i, "")
		}
	}
	for i := range items {
		if strings.Contains(strings.ToLower(shapes[i]), "encrypt") {
			pick(i, "")
		}
	}
	for i := range items {
		pick(i, "")
	}
	var tally strings.Builder
	for i, kind := range order {
		if i > 0 {
			tally.WriteString(", ")
		}
		tally.WriteString(kind + "=" + strconv.Itoa(counts[kind]))
	}
	return "rejection " + strconv.Quote(rejection) + "; items " + tally.String() + "; shapes " + strings.Join(picked, " | ")
}

// itemShape writes a JSON value with its keys, types and roles and without
// its content: a string becomes its length, an array its length and the shape
// of its first element.
func itemShape(value gjson.Result) string {
	switch {
	case value.IsObject():
		var b strings.Builder
		b.WriteByte('{')
		first := true
		value.ForEach(func(key, field gjson.Result) bool {
			if !first {
				b.WriteByte(',')
			}
			first = false
			name := key.String()
			if !shapeName.MatchString(name) {
				name = "?"
			}
			b.WriteString(name + ":")
			if name == "type" || name == "role" {
				b.WriteString(shapeValue(field))
			} else {
				b.WriteString(itemShape(field))
			}
			return true
		})
		b.WriteByte('}')
		return b.String()
	case value.IsArray():
		elements := value.Array()
		if len(elements) == 0 {
			return "[]"
		}
		return "[" + strconv.Itoa(len(elements)) + "x" + itemShape(elements[0]) + "]"
	case value.Type == gjson.String:
		return "str" + strconv.Itoa(len(value.String()))
	case value.Type == gjson.Number:
		return "num"
	case value.Type == gjson.True || value.Type == gjson.False:
		return "bool"
	default:
		return "null"
	}
}

// shapeValue shows a type or role as it is when it looks like one, and
// otherwise as a string of its length.
func shapeValue(value gjson.Result) string {
	if value.Type == gjson.String && shapeName.MatchString(value.String()) {
		return value.String()
	}
	return itemShape(value)
}
