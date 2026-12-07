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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	requestTimeout   = 90 * time.Second
	maxResponseBytes = 4 << 20
	// Long prompts and signatures are cut to this many runes in the evidence.
	maxEvidenceRunes = 360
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
	answered bool
	inputs   int // count_tokens result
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
	for _, block := range r.Content {
		if block["type"] == kind {
			return block
		}
	}
	return nil
}

type request struct {
	label       string
	body        map[string]any
	beta        string
	countTokens bool
}

// ask sends one probe, retrying rate limits, upstream faults and network errors.
func (r *run) ask(ctx context.Context, check *Check, req request) *Exchange {
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return &Exchange{Label: req.label, Error: ctx.Err().Error()}
	}

	body := map[string]any{"model": r.target.Model}
	maps.Copy(body, req.body)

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

	x.Request = r.evidence(body)
	x.Error = r.clip(x.Error)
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
	endpoint := r.target.Endpoint
	if req.countTokens {
		endpoint = strings.Replace(endpoint, "/v1/messages", "/v1/messages/count_tokens", 1)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		x.Error = "invalid endpoint URL"
		return x
	}
	httpReq.Header = r.target.Header.Clone()
	httpReq.Header.Set("Content-Type", "application/json")
	if req.beta != "" {
		beta := req.beta
		if existing := httpReq.Header.Get("anthropic-beta"); existing != "" {
			beta = existing + "," + beta
		}
		httpReq.Header.Set("anthropic-beta", beta)
	}

	started := time.Now()
	resp, err := r.target.Client.Do(httpReq)
	if err != nil {
		x.LatencyMs = time.Since(started).Milliseconds()
		x.Error = networkError(err)
		return x
	}
	defer resp.Body.Close()
	x.Status = resp.StatusCode
	x.Headers = make(map[string]string, len(resp.Header))
	for name := range resp.Header {
		if name != "Set-Cookie" {
			x.Headers[strings.ToLower(name)] = r.clip(resp.Header.Get(name))
		}
	}

	limited := io.LimitReader(resp.Body, maxResponseBytes)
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

// readStream rebuilds the message from its events, so probes read streamed and
// plain replies the same way.
func (x *Exchange) readStream(body io.Reader, started time.Time) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxResponseBytes)
	toolInput := map[int]string{}
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event streamEvent
		if common.Unmarshal([]byte(strings.TrimSpace(data)), &event) != nil || event.Type == "" {
			continue
		}
		if event.Type != "ping" && (len(x.Events) == 0 || x.Events[len(x.Events)-1] != event.Type) {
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
			if event.ContentBlock != nil && event.Index == len(x.reply.Content) {
				x.reply.Content = append(x.reply.Content, event.ContentBlock)
			}
		case "content_block_delta":
			if event.Index < 0 || event.Index >= len(x.reply.Content) {
				continue
			}
			block := x.reply.Content[event.Index]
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
		for i := range typed {
			typed[i] = r.shorten(typed[i])
		}
	case map[string]any:
		for name := range typed {
			typed[name] = r.shorten(typed[name])
		}
	}
	return value
}

func (r *run) clip(text string) string {
	if r.target.Secret != "" {
		text = strings.ReplaceAll(text, r.target.Secret, "***")
	}
	return truncate(text)
}

func truncate(text string) string {
	if utf8.RuneCountInString(text) <= maxEvidenceRunes {
		return text
	}
	runes := []rune(text)
	return fmt.Sprintf("%s … (%d characters)", string(runes[:maxEvidenceRunes]), len(runes))
}
