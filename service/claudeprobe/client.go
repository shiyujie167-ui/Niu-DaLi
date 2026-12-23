package claudeprobe

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	requestTimeout   = 3 * time.Minute
	maxResponseBytes = 4 << 20
	// Long prompts and signatures are cut to this many runes in the evidence.
	maxEvidenceRunes = 360
	// Longer lists, objects and sets of headers are cut in the evidence too.
	maxEvidenceItems = 100
	// answerTokens is the output limit of probes that read the answer.
	answerTokens = 4096
)

// Exchange is one probe request with what came back, as shown to the admin.
type Exchange struct {
	Label     string            `json:"label"`
	Request   any               `json:"request"`
	Status    int               `json:"status"`
	Headers   map[string]string `json:"headers,omitempty"`
	Events    []string          `json:"events,omitempty"`
	Response  any               `json:"response,omitempty"`
	Error     string            `json:"error,omitempty"`
	TTFTMs    int64             `json:"ttft_ms,omitempty"`
	LatencyMs int64             `json:"latency_ms"`

	reply    reply
	sent     time.Time
	answered bool
	inputs   int      // count_tokens result
	models   []string // model list result
	stream   streamAudit
	official bool
}

// streamAudit is what the events of a streamed reply looked like.
type streamAudit struct {
	misnamed  bool // an event line did not name its data
	misplaced bool // events came out of order
	mistyped  bool // a delta did not fit its block
	deltas    int
	first     time.Time
	last      time.Time
}

// received is when the last byte of the reply came in.
func (x *Exchange) received() time.Time {
	return x.sent.Add(time.Duration(x.LatencyMs) * time.Millisecond)
}

// errorType is the Anthropic error type of a refusal, empty in another format.
func (x *Exchange) errorType() string {
	body, _ := x.Response.(map[string]any)
	if body["type"] != "error" {
		return ""
	}
	detail, _ := body["error"].(map[string]any)
	name, _ := detail["type"].(string)
	return name
}

// outcome describes the reply to a request that was expected to be refused.
func (x *Exchange) outcome() string {
	if x.Status == 0 {
		return x.Error
	}
	return strings.TrimSpace(fmt.Sprintf("HTTP %d %s", x.Status, x.errorType()))
}

type reply struct {
	ID                   string            `json:"id"`
	Type                 string            `json:"type"`
	Role                 string            `json:"role"`
	Model                string            `json:"model"`
	Content              []map[string]any  `json:"content"`
	StopReason           string            `json:"stop_reason"`
	StopSequence         string            `json:"stop_sequence,omitempty"`
	Usage                usage             `json:"usage"`
	InputTransformations common.RawMessage `json:"input_transformations,omitempty"`
}

type usage struct {
	InputTokens              int    `json:"input_tokens"`
	CacheCreationInputTokens int    `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int    `json:"cache_read_input_tokens"`
	OutputTokens             int    `json:"output_tokens"`
	ServiceTier              string `json:"service_tier,omitempty"`
	InferenceGeo             string `json:"inference_geo,omitempty"`

	CacheCreation *cacheCreation `json:"cache_creation,omitempty"`
}

// cacheCreation splits written cache tokens by how long they are kept.
type cacheCreation struct {
	FiveMinutes int `json:"ephemeral_5m_input_tokens"`
	OneHour     int `json:"ephemeral_1h_input_tokens"`
}

// prompt is every input token of the request, however it was billed.
func (u usage) prompt() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

func (r reply) text() string {
	var text strings.Builder
	for _, block := range r.Content {
		if block["type"] == "text" {
			part, _ := block["text"].(string)
			text.WriteString(part)
		}
	}
	return text.String()
}

func (r reply) block(kind string) map[string]any {
	if blocks := r.blocks(kind); len(blocks) > 0 {
		return blocks[0]
	}
	return nil
}

func (r reply) blocks(kind string) []map[string]any {
	var found []map[string]any
	for _, block := range r.Content {
		if block["type"] == kind {
			found = append(found, block)
		}
	}
	return found
}

type request struct {
	label       string
	body        map[string]any
	beta        string
	binding     string // what to do with replayed thinking from another conversation
	countTokens bool
	listModels  bool
	official    bool   // goes to the official endpoint instead of the target
	effort      string // overrides the run's thinking effort
}

// reason asks with thinking turned on, in the first style the upstream accepts,
// and remembers the style for the model's next request.
func (r *run) reason(ctx context.Context, check *Check, req request) (*Exchange, reasoningStyle) {
	model, _ := req.body["model"].(string)
	if model == "" {
		model = r.target.Model
	}
	effort := r.target.Options.Effort
	if req.effort != "" {
		effort = req.effort
	}
	styles, remembered := traitsOf(model).reasoningStyles(effort), model+" "+effort
	for {
		r.mu.Lock()
		index := r.styles[remembered]
		r.mu.Unlock()
		styled := req
		styled.body = maps.Clone(req.body)
		styles[index].apply(styled.body)
		x := r.ask(ctx, check, styled)
		refused := x.Status == http.StatusBadRequest && containsAny(x.Error, "thinking", "adaptive", "effort", "output_config", "budget") != ""
		if !refused || index == len(styles)-1 {
			return x, styles[index]
		}
		r.mu.Lock()
		r.styles[remembered] = max(r.styles[remembered], index+1)
		r.mu.Unlock()
	}
}

// ask sends one probe, retrying rate limits, upstream faults and network errors.
func (r *run) ask(ctx context.Context, check *Check, req request) *Exchange {
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return &Exchange{Label: req.label, Error: ctx.Err().Error()}
	}

	var body map[string]any
	if !req.listModels {
		body = map[string]any{"model": r.target.Model}
		maps.Copy(body, req.body)
	}
	if thinking, ok := body["thinking"].(map[string]any); ok && req.binding != "" {
		thinking = maps.Clone(thinking)
		thinking["block_binding"] = map[string]any{"prefix_mismatch_behavior": req.binding}
		body["thinking"] = thinking
		req.beta = thinkingBindingBeta
	}

	var x *Exchange
	for attempt := range 3 {
		x = r.attempt(ctx, req, body)
		if x.Status == http.StatusTooManyRequests || x.Status == 529 {
			r.mu.Lock()
			r.throttled++
			r.mu.Unlock()
		}
		retryable := x.Status == http.StatusTooManyRequests || x.Status >= 500 || (x.Status == 0 && attempt == 0)
		if x.answered || !retryable || attempt == 2 || ctx.Err() != nil {
			break
		}
		select {
		case <-time.After(r.target.RetryDelay << attempt):
		case <-ctx.Done():
		}
	}

	// A safety filter that stops a harmless probe says nothing about the channel.
	if x.answered && x.reply.StopReason == "refusal" {
		x.answered, x.Error = false, "the safety filter of the model declined the probe"
	}
	// Models that think without being asked can spend the whole limit on it.
	if limit, _ := body["max_tokens"].(int); x.answered && x.reply.StopReason == "max_tokens" && limit >= answerTokens && x.reply.text() == "" {
		x.answered, x.Error = false, "the reply ended before its answer"
	}
	x.Request = r.evidence(body)
	x.Error = r.clip(x.Error)
	x.official = req.official
	r.mu.Lock()
	check.Evidence = append(check.Evidence, x)
	r.exchanges = append(r.exchanges, x)
	r.mu.Unlock()
	return x
}

func (r *run) attempt(ctx context.Context, req request, body map[string]any) (x *Exchange) {
	x = &Exchange{Label: req.label}
	// Some probes ask from goroutines of their own, where finish cannot recover.
	defer func() {
		if reason := recover(); reason != nil {
			common.SysError(common.LogText("claude probe request %s panicked: %v", req.label, reason))
			x = &Exchange{Label: req.label, Error: "the reply could not be read"}
		}
	}()
	payload, err := common.Marshal(body)
	if err != nil {
		x.Error = err.Error()
		return x
	}
	client, endpoint, header, method := r.target.Client, r.target.Endpoint, r.target.Header, http.MethodPost
	if req.official {
		client, endpoint, header = r.target.Official.Client, r.target.Official.Endpoint, r.target.Official.Header
	}
	switch {
	case req.countTokens:
		endpoint = strings.Replace(endpoint, "/v1/messages", "/v1/messages/count_tokens", 1)
	case req.listModels:
		endpoint = strings.Replace(endpoint, "/v1/messages", "/v1/models?limit=1000", 1)
		method, payload = http.MethodGet, nil
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		x.Error = "invalid endpoint URL"
		return x
	}
	httpReq.Header = header.Clone()
	httpReq.Header.Set("Content-Type", "application/json")
	if req.beta != "" {
		beta := req.beta
		if existing := httpReq.Header.Get("anthropic-beta"); existing != "" {
			beta = existing + "," + beta
		}
		httpReq.Header.Set("anthropic-beta", beta)
	}

	started := time.Now()
	x.sent = started
	resp, err := client.Do(httpReq)
	if err != nil {
		x.LatencyMs = time.Since(started).Milliseconds()
		x.Error = networkError(err)
		return x
	}
	defer resp.Body.Close()
	x.Status = resp.StatusCode
	x.Headers = make(map[string]string, len(resp.Header))
	for name := range resp.Header {
		if name != "Set-Cookie" && len(x.Headers) < maxEvidenceItems {
			x.Headers[strings.ToLower(r.clip(name))] = r.clip(resp.Header.Get(name))
		}
	}

	limited := io.LimitReader(replyReader{resp.Body, &r.unread}, maxResponseBytes)
	if x.Status == http.StatusOK && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		err = x.readStream(limited, started)
		x.LatencyMs = time.Since(started).Milliseconds()
		x.Response = r.evidence(x.reply)
		if err != nil {
			x.Error = networkError(err)
		} else if !x.answered && x.Error == "" {
			x.Error = "the stream ended early"
		}
		return x
	}

	raw, err := io.ReadAll(limited)
	x.LatencyMs = time.Since(started).Milliseconds()
	if err != nil {
		x.Error = networkError(err)
		return x
	}
	var parsed any
	if common.Unmarshal(raw, &parsed) != nil {
		x.Response = r.clip(string(raw))
		x.Error = r.clip(strings.TrimSpace(string(raw)))
		return x
	}
	x.Response = r.shorten(parsed)
	if x.Status != http.StatusOK {
		x.Error = errorMessage(parsed)
		return x
	}
	if req.listModels {
		var list struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		x.answered = common.Unmarshal(raw, &list) == nil
		for _, model := range list.Data {
			x.models = append(x.models, model.ID)
		}
		return x
	}
	if req.countTokens {
		var counted struct {
			InputTokens int `json:"input_tokens"`
		}
		x.answered = common.Unmarshal(raw, &counted) == nil && counted.InputTokens > 0
		x.inputs = counted.InputTokens
		return x
	}
	if common.Unmarshal(raw, &x.reply) != nil || x.reply.Content == nil {
		x.Error = errorMessage(parsed)
		return x
	}
	x.answered = true
	return x
}

type streamEvent struct {
	Type                 string            `json:"type"`
	Index                int               `json:"index"`
	Message              *reply            `json:"message"`
	ContentBlock         map[string]any    `json:"content_block"`
	Delta                map[string]any    `json:"delta"`
	Usage                *usage            `json:"usage"`
	InputTransformations common.RawMessage `json:"input_transformations"`
	Error                any               `json:"error"`
}

var deltaBlocks = map[string]string{
	"text_delta": "text", "citations_delta": "text", "thinking_delta": "thinking", "signature_delta": "thinking", "input_json_delta": "tool_use",
}

// readStream rebuilds the message from its events, so probes read streamed and
// plain replies the same way, and notes what is wrong with the events.
func (x *Exchange) readStream(body io.Reader, started time.Time) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxResponseBytes)
	toolInput := map[int]string{}
	named, open, blocks := "", -1, 0
	for scanner.Scan() {
		if name, ok := strings.CutPrefix(scanner.Text(), "event:"); ok {
			named = strings.TrimSpace(name)
			continue
		}
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event streamEvent
		if common.Unmarshal([]byte(strings.TrimSpace(data)), &event) != nil || event.Type == "" {
			x.stream.misnamed = true
			continue
		}
		x.stream.misnamed = x.stream.misnamed || named != event.Type
		named = ""
		if event.Type == "ping" {
			continue
		}
		if (event.Type == "message_start") != (len(x.Events) == 0) || x.answered {
			x.stream.misplaced = true
		}
		if len(x.Events) == 0 || x.Events[len(x.Events)-1] != event.Type {
			x.Events = append(x.Events, event.Type)
		}
		if x.TTFTMs == 0 && (event.Type == "content_block_start" || event.Type == "content_block_delta") {
			x.TTFTMs = max(time.Since(started).Milliseconds(), 1)
		}
		switch event.Type {
		case "message_start":
			if event.Message != nil {
				x.reply = *event.Message
				x.reply.Content = []map[string]any{}
			}
		case "content_block_start":
			x.stream.misplaced = x.stream.misplaced || open >= 0 || event.Index != blocks
			open = event.Index
			blocks++
			if event.ContentBlock != nil && event.Index == len(x.reply.Content) {
				x.reply.Content = append(x.reply.Content, event.ContentBlock)
			}
		case "content_block_stop":
			x.stream.misplaced = x.stream.misplaced || event.Index != open
			open = -1
		case "content_block_delta":
			x.stream.misplaced = x.stream.misplaced || event.Index != open
			x.stream.deltas++
			x.stream.last = time.Now()
			if x.stream.deltas == 1 {
				x.stream.first = x.stream.last
			}
			if event.Index < 0 || event.Index >= len(x.reply.Content) {
				continue
			}
			block := x.reply.Content[event.Index]
			kind, _ := event.Delta["type"].(string)
			x.stream.mistyped = x.stream.mistyped || deltaBlocks[kind] != block["type"]
			for _, field := range []string{"text", "thinking", "signature"} {
				if part, ok := event.Delta[field].(string); ok {
					current, _ := block[field].(string)
					block[field] = current + part
				}
			}
			if part, ok := event.Delta["partial_json"].(string); ok {
				toolInput[event.Index] += part
			}
		case "message_delta":
			x.stream.misplaced = x.stream.misplaced || open >= 0
			x.reply.StopReason, _ = event.Delta["stop_reason"].(string)
			x.reply.StopSequence, _ = event.Delta["stop_sequence"].(string)
			if event.Usage != nil {
				x.reply.Usage.OutputTokens = event.Usage.OutputTokens
				// Some relays only know the input usage at the end.
				if event.Usage.prompt() > 0 {
					x.reply.Usage.InputTokens = event.Usage.InputTokens
					x.reply.Usage.CacheCreationInputTokens = event.Usage.CacheCreationInputTokens
					x.reply.Usage.CacheReadInputTokens = event.Usage.CacheReadInputTokens
				}
			}
		case "message_stop":
			x.answered = true
		case "error":
			x.Error = errorMessage(map[string]any{"error": event.Error})
		}
	}
	for index, input := range toolInput {
		var parsed any
		if common.UnmarshalJsonStr(input, &parsed) == nil {
			x.reply.Content[index]["input"] = parsed
		}
	}
	return scanner.Err()
}

// errorMessage finds the readable part of an API error body.
func errorMessage(body any) string {
	fields, _ := body.(map[string]any)
	switch detail := fields["error"].(type) {
	case string:
		return detail
	case map[string]any:
		if message, ok := detail["message"].(string); ok {
			return truncate(message)
		}
	}
	for _, name := range []string{"message", "detail", "msg"} {
		if message, ok := fields[name].(string); ok {
			return truncate(message)
		}
	}
	return "unexpected response body"
}

// networkError drops the request URL, which names the upstream, from an error.
func networkError(err error) string {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("no complete response within %d seconds", int(requestTimeout.Seconds()))
	}
	return common.MaskSensitiveInfo(err.Error())
}

// replyReader reads a reply as far as the run may still read.
type replyReader struct {
	body   io.Reader
	unread *atomic.Int64
}

func (r replyReader) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	// Reserve before touching the body: other replies share this budget.
	// Do not hold a lock across a potentially slow network read.
	for {
		left := r.unread.Load()
		if left <= 0 {
			return 0, errors.New("the endpoint sent more data than a test reads")
		}
		reserved := min(left, int64(len(buffer)))
		if !r.unread.CompareAndSwap(left, left-reserved) {
			continue
		}
		n, err := r.body.Read(buffer[:reserved:reserved])
		r.unread.Add(reserved - int64(n))
		return n, err
	}
}

// evidence copies a value into plain JSON with secrets removed and long text cut.
func (r *run) evidence(value any) any {
	raw, err := common.Marshal(value)
	if err != nil {
		return nil
	}
	var plain any
	if common.Unmarshal(raw, &plain) != nil {
		return nil
	}
	return r.shorten(plain)
}

func (r *run) shorten(value any) any {
	switch typed := value.(type) {
	case string:
		return r.clip(typed)
	case []any:
		// A copy, so that what is cut off does not stay in memory.
		kept := slices.Clone(typed[:min(len(typed), maxEvidenceItems)])
		for i := range kept {
			kept[i] = r.shorten(kept[i])
		}
		return kept
	case map[string]any:
		kept := make(map[string]any, min(len(typed), maxEvidenceItems))
		for name := range typed {
			if len(kept) < maxEvidenceItems {
				kept[name] = r.shorten(typed[name])
			}
		}
		return kept
	}
	return value
}

func (r *run) clip(text string) string {
	return truncate(r.target.Mask(text))
}

// Mask removes the target's credentials from text.
func (t Target) Mask(text string) string {
	for _, secret := range t.Secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

func truncate(text string) string {
	if utf8.RuneCountInString(text) <= maxEvidenceRunes {
		return text
	}
	runes := []rune(text)
	return fmt.Sprintf("%s … (%d characters)", string(runes[:maxEvidenceRunes]), len(runes))
}
