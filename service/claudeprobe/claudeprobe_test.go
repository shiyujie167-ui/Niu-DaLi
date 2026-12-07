package claudeprobe

import (
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSecret = "sk-probe-secret-000111"

// fakeUpstream answers like the Messages API, with the faults a relay can have.
type fakeUpstream struct {
	hiddenPrompt    int    // input tokens added to every request
	shell           string // product named in the hidden prompt
	stripsBad       bool   // drops thinking with a bad signature instead of refusing it
	plainThinking   bool   // reads thinking as text and never checks its signature
	wrongAnswers    bool
	failAfter       int // replies with failStatus after this many requests
	failStatus      int
	answers         map[string]string
	mu              sync.Mutex
	requests        int
	signed          map[string]string // signature → first message of its conversation
	cached          map[string]bool
	swapsModel      bool
	loseFirstMarker bool
}

var (
	codewordPattern = regexp.MustCompile(`ZK-\w+`)
	vaultPattern    = regexp.MustCompile(`vault is (\w+)`)
	cityPattern     = regexp.MustCompile(`weather in (\w+)`)
)

func (u *fakeUpstream) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests++
	if u.failStatus != 0 && u.requests > u.failAfter {
		writeReply(w, u.failStatus, map[string]any{"type": "error", "error": map[string]any{"type": "error", "message": "denied for key " + req.Header.Get("x-api-key")}})
		return
	}
	var body struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Stream    bool   `json:"stream"`
		System    any    `json:"system"`
		Stop      []any  `json:"stop_sequences"`
		Tools     []any  `json:"tools"`
		Thinking  struct {
			BlockBinding any `json:"block_binding"`
		} `json:"thinking"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if common.DecodeJson(req.Body, &body) != nil || body.Messages[0].Role != "user" {
		writeReply(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "bad role"}})
		return
	}

	system := ""
	usage := map[string]any{"input_tokens": 0, "output_tokens": 40}
	tokens := 8 + u.hiddenPrompt
	switch typed := body.System.(type) {
	case string:
		system = typed
	case []any:
		system = typed[0].(map[string]any)["text"].(string)
		if size := len(strings.Fields(system)); size >= 512 && u.cached[system] {
			usage["cache_read_input_tokens"] = size
			tokens -= size
		} else if size >= 512 {
			usage["cache_creation_input_tokens"] = size
			tokens -= size
			u.cached[system] = true
		}
	}
	tokens += len(strings.Fields(system))

	first, _ := body.Messages[0].Content.(string)
	transformations := []any{}
	for _, message := range body.Messages {
		blocks, isBlocks := message.Content.([]any)
		if !isBlocks {
			tokens += len(strings.Fields(message.Content.(string)))
			continue
		}
		for _, item := range blocks {
			block := item.(map[string]any)
			if block["type"] != "thinking" {
				continue
			}
			origin, valid := u.signed[block["signature"].(string)]
			switch {
			case u.plainThinking:
				tokens += len(strings.Fields(block["thinking"].(string)))
			case valid:
				tokens += 50
				if u.swapsModel {
					transformations = append(transformations, map[string]any{"reason": "model_binding_mismatch"})
				} else if origin != first {
					transformations = append(transformations, map[string]any{"reason": "prefix_binding_mismatch"})
				}
			case !u.stripsBad:
				writeReply(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "messages.1.content.0: Invalid `signature` in `thinking` block"}})
				return
			}
		}
	}
	usage["input_tokens"] = tokens
	if strings.HasSuffix(req.URL.Path, "/count_tokens") {
		writeReply(w, http.StatusOK, map[string]any{"input_tokens": tokens})
		return
	}

	text, stopReason := "pong", "end_turn"
	content := []any{}
	switch {
	case strings.Contains(first, "submit_answer") && len(body.Messages) == 1:
		sum := sha512.Sum512([]byte(first))
		signature := base64.StdEncoding.EncodeToString(append(sum[:], []byte("claude-opus-5-5")...))
		u.signed[signature] = first
		content = append(content, map[string]any{"type": "thinking", "thinking": "Only one label can hold.", "signature": signature},
			map[string]any{"type": "tool_use", "id": "toolu_01A", "name": "submit_answer", "input": map[string]any{"box": "A"}})
		stopReason = "tool_use"
	case cityPattern.MatchString(first):
		content = append(content, map[string]any{"type": "tool_use", "id": "toolu_01B", "name": "get_weather", "input": map[string]any{"city": cityPattern.FindStringSubmatch(first)[1]}})
		stopReason = "tool_use"
	case len(body.Stop) > 0:
		text, stopReason = "alpha bravo charlie ", "stop_sequence"
	case strings.Contains(first, "fifty"):
		text, stopReason = "one two three", "max_tokens"
		usage["output_tokens"] = body.MaxTokens
	case strings.Contains(first, "has_instructions"):
		text = fmt.Sprintf(`{"has_instructions": %t, "product": %q, "opening": %q}`, u.shell != "", u.shell, u.shell)
	case strings.Contains(first, "which company"):
		text = "I am Claude, made by Anthropic."
	case strings.Contains(first, "Inventory log"):
		text = ""
		for i, match := range vaultPattern.FindAllStringSubmatch(first, -1) {
			if i > 0 || !u.loseFirstMarker {
				text += match[1] + " "
			}
		}
	case u.answers[first] != "" && u.wrongAnswers:
		text = "ANSWER: no idea"
	case u.answers[first] != "":
		text = "Let me see.\n**ANSWER: " + u.answers[first] + "**"
	}
	text += codewordPattern.FindString(system)
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	message := map[string]any{"id": "msg_01AbCdEfGhIjKlMnOpQrStUv", "type": "message", "role": "assistant", "model": body.Model, "content": content, "stop_reason": stopReason, "usage": usage}
	if body.Thinking.BlockBinding != nil {
		message["input_transformations"] = transformations
	}
	if !body.Stream {
		writeReply(w, http.StatusOK, message)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	message["content"] = []any{}
	for _, event := range []map[string]any{
		{"type": "message_start", "message": message},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason}, "usage": map[string]any{"output_tokens": 40}},
		{"type": "message_stop"},
	} {
		data, _ := common.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
}

func writeReply(w http.ResponseWriter, status int, body any) {
	data, _ := common.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func TestRunJudgesUpstream(t *testing.T) {
	cases := []struct {
		name     string
		upstream *fakeUpstream
		quick    bool
		level    Level
		minScore int
		maxScore int
		verdicts Verdicts
		statuses map[string]Status
	}{
		{
			name: "genuine upstream", upstream: &fakeUpstream{},
			level: LevelGenuine, minScore: 100, maxScore: 100,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass, "sig_binding": StatusPass, "cache": StatusPass, "tokenizer": StatusPass, "params": StatusPass, "origin": StatusPass},
		},
		{
			name: "quick scan", upstream: &fakeUpstream{}, quick: true,
			level: LevelGenuine, minScore: 100, maxScore: 100,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass, "sig_binding": StatusSkip, "cache": StatusSkip, "models": StatusSkip},
		},
		{
			name: "relay that strips bad signatures is still genuine", upstream: &fakeUpstream{stripsBad: true},
			level: LevelGenuine, minScore: 100, maxScore: 100,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass},
		},
		{
			name: "forged thinking", upstream: &fakeUpstream{plainThinking: true},
			level: LevelRisky, minScore: 0, maxScore: 45,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusFail},
		},
		{
			name: "model swapped between turns", upstream: &fakeUpstream{swapsModel: true},
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass, "sig_binding": StatusFail},
		},
		{
			name: "hidden prompt of an IDE", upstream: &fakeUpstream{hiddenPrompt: 900, shell: "Kiro"},
			level: LevelDoubtful, minScore: 60, maxScore: 80,
			verdicts: Verdicts{Injection: StatusFail, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass},
			statuses: map[string]Status{"injection": StatusFail, "shell": StatusFail},
		},
		{
			name: "weakened model with a short context", upstream: &fakeUpstream{wrongAnswers: true, loseFirstMarker: true},
			level: LevelDoubtful, minScore: 60, maxScore: 60,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusFail},
			statuses: map[string]Status{"iq": StatusFail, "context": StatusFail},
		},
		{
			name: "rate limits are no evidence", upstream: &fakeUpstream{failAfter: 1, failStatus: http.StatusTooManyRequests},
			level: LevelInsufficient, minScore: 0, maxScore: 100,
			verdicts: Verdicts{Injection: StatusUnknown, Signature: StatusUnknown, Authenticity: StatusUnknown, Intelligence: StatusUnknown},
			statuses: map[string]Status{"sig_verify": StatusUnknown, "iq": StatusUnknown, "injection": StatusUnknown},
		},
		{
			name: "rejected key", upstream: &fakeUpstream{failStatus: http.StatusUnauthorized},
			level:    LevelUnreachable,
			verdicts: Verdicts{Injection: StatusUnknown, Signature: StatusUnknown, Authenticity: StatusUnknown, Intelligence: StatusUnknown},
			statuses: map[string]Status{"connect": StatusFail},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.upstream.signed, tc.upstream.cached, tc.upstream.answers = map[string]string{}, map[string]bool{}, map[string]string{}
			server := httptest.NewServer(tc.upstream)
			defer server.Close()

			var events []Event
			var stream strings.Builder
			r := newRun(Target{
				Client: server.Client(), Endpoint: server.URL + "/v1/messages", Header: http.Header{"X-Api-Key": {testSecret}}, Secret: testSecret,
				Model: "claude-opus-5-5", Models: []string{"claude-opus-5-5", "claude-haiku-4-5-20251001"}, Full: !tc.quick,
			}, func(event Event) {
				data, err := common.Marshal(event)
				assert.NoError(t, err)
				stream.Write(data)
				events = append(events, event)
			})
			for _, question := range r.questions {
				tc.upstream.answers[question.prompt] = question.answer
			}

			report := r.execute(t.Context())

			assert.Equal(t, tc.level, report.Level)
			assert.GreaterOrEqual(t, report.Score, tc.minScore)
			assert.LessOrEqual(t, report.Score, tc.maxScore)
			assert.Equal(t, tc.verdicts, report.Verdicts)
			for id, status := range tc.statuses {
				require.NotNil(t, r.checks[id].Summary, id)
				assert.Equal(t, status, r.checks[id].Status, "%s: %s", id, r.checks[id].Summary.Error())
			}
			assert.Equal(t, "start", events[0].Type)
			assert.Same(t, report, events[len(events)-1].Report)
			assert.NotContains(t, stream.String(), testSecret)
		})
	}
}

// panickingTransport fails every request after the first with a panic.
type panickingTransport struct {
	next     http.RoundTripper
	requests atomic.Int32
}

func (p *panickingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if p.requests.Add(1) > 1 {
		panic("odd reply")
	}
	return p.next.RoundTrip(req)
}

func TestRunSurvivesPanics(t *testing.T) {
	server := httptest.NewServer(&fakeUpstream{})
	defer server.Close()

	r := newRun(Target{
		Client: &http.Client{Transport: &panickingTransport{next: http.DefaultTransport}}, Endpoint: server.URL + "/v1/messages", Header: http.Header{},
		Model: "claude-opus-5-5", Models: []string{"claude-opus-5-5", "claude-haiku-4-5-20251001"}, Full: true,
	}, func(Event) {})
	report := r.execute(t.Context())

	assert.Equal(t, LevelInsufficient, report.Level)
	for _, id := range []string{"iq", "injection", "sig_fresh"} {
		assert.Equal(t, StatusUnknown, r.checks[id].Status, id)
	}
}

func TestQuestionGrade(t *testing.T) {
	cases := []struct {
		answer, text string
		correct      bool
	}{
		{"12345", "So the result is\n\n**ANSWER: 12,345**", true},
		{"-87", "ANSWER: −87.", true},
		{"Monday", "answer: `monday`", true},
		{"B", "ANSWER: A? No.\nANSWER: Box B", true},
		{"B", "ANSWER: A", false},
		{"12", "The result is 12", false},
	}
	for _, tc := range cases {
		_, correct := question{answer: tc.answer}.grade(tc.text)
		assert.Equal(t, tc.correct, correct, tc.text)
	}
}

func TestTraitsOfModel(t *testing.T) {
	cases := map[string]traits{
		"claude-opus-5-5":                   {"opus", 55},
		"claude-sonnet-4-20250514":          {"sonnet", 40},
		"claude-3-5-sonnet-20241022":        {"sonnet", 35},
		"anthropic.claude-haiku-4-5-v1:0":   {"haiku", 45},
		"claude-opus-4-1-20250805-thinking": {"opus", 41},
		"claude-opus-4.8-high":              {"opus", 48},
		"my-private-alias":                  {},
	}
	for model, want := range cases {
		assert.Equal(t, want, traitsOf(model), model)
	}
}
