package claudeprobe

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// echoPrompt is sent both plain and streamed, so the two can be compared.
const echoPrompt = "Reply with exactly one word: pong"

const maxCheckedModels = 20

// ModelResult is the short audit of one model on the channel.
type ModelResult struct {
	Model       string `json:"model"`
	Status      Status `json:"status"`
	Available   bool   `json:"available"`
	Returned    string `json:"returned,omitempty"`
	LatencyMs   int64  `json:"latency_ms"`
	InputTokens int    `json:"input_tokens,omitempty"`
	Signature   Status `json:"signature"` // whether its thinking is signed for this model
	Reasoning   Status `json:"reasoning"` // whether it solved the puzzle
	Error       string `json:"error,omitempty"`
}

func (r *run) checkConnect(ctx context.Context, check *Check) {
	x := r.ask(ctx, check, request{label: "plain request", body: map[string]any{
		"max_tokens": answerTokens, "messages": []any{userMessage(echoPrompt)},
	}})
	if !x.answered {
		r.unreachable = true
		check.inconclusive(x)
		check.Status = StatusFail
		return
	}
	reply := x.reply
	check.metric("model", reply.Model)
	check.expect("id", strings.HasPrefix(reply.ID, "msg_"), StatusWarn, "msg_…", reply.ID)
	check.expect("type", reply.Type == "message", StatusFail, "message", reply.Type)
	check.expect("role", reply.Role == "assistant", StatusFail, "assistant", reply.Role)
	check.expect("content[].type", reply.block("text") != nil, StatusFail, "text", fmt.Sprintf("%d blocks", len(reply.Content)))
	check.expect("stop_reason", reply.StopReason == "end_turn", StatusWarn, "end_turn", reply.StopReason)
	check.expect("usage.input_tokens", reply.Usage.prompt() > 0, StatusFail, "> 0", fmt.Sprint(reply.Usage.prompt()))
	check.expect("usage.output_tokens", reply.Usage.OutputTokens > 0, StatusFail, "> 0", fmt.Sprint(reply.Usage.OutputTokens))
	check.expect("content-type", strings.Contains(x.Headers["content-type"], "application/json"), StatusWarn, "application/json", x.Headers["content-type"])
	check.expect("model", sameModel(r.target.Model, reply.Model), StatusFail, r.target.Model, reply.Model)
	check.judge()
	switch {
	case !sameModel(r.target.Model, reply.Model):
		check.conclude(StatusFail, "Asked for {{requested}}, but the reply came from {{returned}}", map[string]any{"requested": r.target.Model, "returned": reply.Model})
		check.scoreCap = redLine
	case check.Status == StatusPass:
		check.conclude(StatusPass, "Connected, standard Messages API reply")
	}
}

// sameModel compares family and version, because a reply may add a date or a
// provider prefix. A name that says neither must at least be a Claude model.
func sameModel(requested, returned string) bool {
	want, got := traitsOf(requested), traitsOf(returned)
	if want.version == 0 || got.version == 0 {
		return requested == returned || strings.Contains(strings.ToLower(returned), "claude")
	}
	return want == got
}

func (r *run) checkStream(ctx context.Context, check *Check) {
	r.ask(ctx, check, request{label: "streamed request", body: map[string]any{
		"max_tokens": answerTokens, "stream": true, "messages": []any{userMessage(echoPrompt)},
	}})
	x := r.ask(ctx, check, request{label: "longer streamed request", body: map[string]any{
		"max_tokens": answerTokens, "stream": true, "messages": []any{userMessage("Write the numbers from one to eighty in English words, separated by commas.")},
	}})
	if !x.answered {
		check.inconclusive(x)
		return
	}
	if x.Events == nil {
		check.conclude(StatusFail, "The upstream ignored the streaming request")
		return
	}
	var missing []string
	for _, name := range []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"} {
		if !slices.Contains(x.Events, name) {
			missing = append(missing, name)
		}
	}
	spread := x.stream.last.Sub(x.stream.first)
	// A buffered reply is sent at once after the whole generation time.
	buffered := x.stream.deltas < 4 || (spread < 50*time.Millisecond && x.LatencyMs > 2000)
	check.expect("All event types", len(missing) == 0, StatusFail, "6", strings.Join(missing, ", "))
	check.expect("Event order", !x.stream.misplaced, StatusFail, "message_start → … → message_stop", "")
	check.expect("Event names", !x.stream.misnamed, StatusWarn, "event: = data.type", "")
	check.expect("Delta types", !x.stream.mistyped, StatusFail, "text_delta, thinking_delta, signature_delta", "")
	check.expect("message_delta.stop_reason", x.reply.StopReason != "", StatusFail, "end_turn", x.reply.StopReason)
	check.expect("message_delta.usage", x.reply.Usage.OutputTokens > 0, StatusFail, "> 0", fmt.Sprint(x.reply.Usage.OutputTokens))
	check.expect("message_start.usage", x.reply.Usage.prompt() > 0, StatusFail, "> 0", fmt.Sprint(x.reply.Usage.prompt()))
	check.expect("Sent while generated", !buffered, r.tolerance(), "≥ 4 deltas", fmt.Sprintf("%d deltas, %d ms", x.stream.deltas, spread.Milliseconds()))
	check.judge()
	switch {
	case check.Status == StatusPass:
		check.conclude(StatusPass, "Complete event sequence, first token after {{ms}} ms", map[string]any{"ms": x.TTFTMs})
	case len(missing) > 0:
		check.conclude(StatusFail, "The event sequence is incomplete: {{events}}", map[string]any{"events": strings.Join(x.Events, " → ")})
	}
}

func (r *run) checkParams(ctx context.Context, check *Check) {
	stop := r.ask(ctx, check, request{label: "stop sequence", body: map[string]any{
		"max_tokens": answerTokens, "stop_sequences": []string{"delta"}, "metadata": map[string]any{"user_id": "quality-probe"},
		"messages": []any{userMessage("Reply with only these words: alpha bravo charlie delta echo foxtrot")},
	}})
	invalid := r.ask(ctx, check, request{label: "invalid request", body: map[string]any{
		"max_tokens": 16, "messages": []any{map[string]any{"role": "narrator", "content": "Hi"}},
	}})
	if !stop.answered {
		check.inconclusive(stop)
		return
	}
	check.expect("stop_reason", stop.reply.StopReason == "stop_sequence", StatusFail, "stop_sequence", stop.reply.StopReason)
	// Relays that rebuild the reply often lose the matched sequence and nothing else.
	check.expect("stop_sequence", stop.reply.StopSequence == "delta", r.tolerance(), "delta", stop.reply.StopSequence)
	check.expect("Text ends before the stop sequence", !strings.Contains(stop.reply.text(), "delta"), StatusFail, "alpha bravo charlie", stop.reply.text())
	// Without an answer nothing is known of the refusal, without its body only the status.
	refused, format := StatusFail, StatusWarn
	if invalid.Status == 0 || invalid.Status == http.StatusTooManyRequests || invalid.Status >= 500 {
		refused, format = StatusUnknown, StatusUnknown
	} else if invalid.Response == nil {
		format = StatusUnknown
	}
	check.expect("Invalid role is refused", invalid.Status == http.StatusBadRequest, refused, "HTTP 400", invalid.outcome())
	check.expect("Error format", invalid.errorType() == "invalid_request_error", format, "invalid_request_error", invalid.errorType())
	check.judge()
	if check.Status == StatusPass && format != StatusUnknown {
		check.conclude(StatusPass, "Parameters and errors behave like the Anthropic API")
	}
}

// checkModels runs a short audit of every model: whether it answers under its
// own name, adds a prompt, signs its thinking and can reason.
func (r *run) checkModels(ctx context.Context, check *Check) {
	models := r.target.Models
	if len(models) > maxCheckedModels {
		models = models[:maxCheckedModels]
	}
	if len(models) < 2 {
		check.conclude(StatusSkip, "Only one model to test")
		return
	}
	results := make([]ModelResult, len(models))
	var wg sync.WaitGroup
	for i, model := range models {
		wg.Go(func() { results[i] = r.auditModel(ctx, check, model) })
	}
	wg.Wait()
	r.models = results

	available := 0
	for _, result := range results {
		if result.Available {
			available++
		}
		check.Items = append(check.Items, Item{Name: result.Model, Status: result.Status, Expected: result.Model, Actual: result.Returned + result.Error})
	}
	check.judge()
	params := map[string]any{"available": available, "total": len(results)}
	if check.Status == StatusPass || available < len(results) {
		check.conclude(check.Status, "{{available}} of {{total}} models answer", params)
	}
}

func (r *run) auditModel(ctx context.Context, check *Check, model string) ModelResult {
	x := r.ask(ctx, check, request{label: model, body: map[string]any{"model": model, "max_tokens": 16, "messages": []any{userMessage("Hi")}}})
	result := ModelResult{
		Model: model, Available: x.answered, Returned: x.reply.Model, LatencyMs: x.LatencyMs, InputTokens: x.reply.Usage.prompt(), Error: x.Error,
		Status: StatusPass, Signature: StatusUnknown, Reasoning: StatusUnknown,
	}
	if !x.answered {
		result.Status = StatusWarn
		return result
	}

	puzzle, box := boxPuzzle()
	solved, _ := r.reason(ctx, check, request{label: model + ": puzzle", effort: r.target.Options.signingEffort(), body: map[string]any{
		"model": model, "max_tokens": 16000, "stream": true, "messages": []any{userMessage(puzzle + answerFormat)},
	}})
	if solved.answered {
		result.Reasoning = StatusFail
		if _, correct := (question{answer: box}).grade(solved.reply.text()); correct {
			result.Reasoning = StatusPass
		}
	}
	if block := solved.reply.block("thinking"); block != nil {
		text, _ := block["signature"].(string)
		signature := decodeSignature(text)
		result.Signature = StatusPass
		if text == "" || (signature.Model != "" && !sameModel(model, signature.Model)) {
			result.Signature = StatusFail
		}
	}
	switch {
	case !sameModel(model, result.Returned) || result.Signature == StatusFail || result.InputTokens > injectedTokens:
		result.Status = StatusFail
	case result.Reasoning == StatusFail:
		result.Status = StatusWarn
	}
	return result
}

// checkErrors sends requests the Anthropic API refuses. A relay that answers
// them rebuilds the request; one that answers most of them is another backend.
func (r *run) checkErrors(ctx context.Context, check *Check) {
	tool := map[string]any{"name": "note", "description": "Keeps a note.", "input_schema": map[string]any{"type": "object", "properties": map[string]any{}}}
	ping := []any{userMessage("Hi")}
	cases := []struct {
		name string
		body map[string]any
	}{
		{"max_tokens: -1", map[string]any{"max_tokens": -1, "messages": ping}},
		{"max_tokens missing", map[string]any{"messages": ping}},
		{"messages: []", map[string]any{"max_tokens": 16, "messages": []any{}}},
		{"role: narrator", map[string]any{"max_tokens": 16, "messages": []any{map[string]any{"role": "narrator", "content": "Hi"}}}},
		{"content: \"\"", map[string]any{"max_tokens": 16, "messages": []any{userMessage("")}}},
		{"content[].type: hologram", map[string]any{"max_tokens": 16, "messages": []any{userMessage([]any{map[string]any{"type": "hologram", "text": "Hi"}})}}},
		{"temperature: 3", map[string]any{"max_tokens": 16, "temperature": 3, "messages": ping}},
		{"probe_field: 1", map[string]any{"max_tokens": 16, "probe_field": 1, "messages": ping}},
		{"tool_result without tool_use", map[string]any{"max_tokens": 16, "tools": []any{tool}, "messages": []any{userMessage([]any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_01Missing", "content": "ok"}})}}},
		{"tool_choice: missing tool", map[string]any{"max_tokens": 16, "tools": []any{tool}, "tool_choice": map[string]any{"type": "tool", "name": "missing"}, "messages": ping}},
	}
	results := make([]*Exchange, len(cases))
	var wg sync.WaitGroup
	for i, invalid := range cases {
		wg.Go(func() { results[i] = r.ask(ctx, check, request{label: invalid.name, body: invalid.body}) })
	}
	wg.Wait()
	accepted := 0
	for i, x := range results {
		status := StatusUnknown
		switch {
		case x.answered:
			accepted++
			status = r.tolerance()
		case x.Status == http.StatusBadRequest && x.errorType() == "invalid_request_error":
			status = StatusPass
		case x.Status == http.StatusBadRequest && x.Response == nil:
			// Refused, but the body that tells the type was not read.
		case x.Status >= 400 && x.Status < 500 && x.Status != http.StatusTooManyRequests:
			status = StatusWarn
		}
		check.Items = append(check.Items, Item{Name: cases[i].name, Status: status, Expected: "HTTP 400 invalid_request_error", Actual: x.outcome()})
	}
	check.judge()
	if accepted*2 > len(cases) {
		check.conclude(StatusFail, "{{accepted}} of {{total}} invalid requests were accepted: the backend does not behave like Claude", map[string]any{"accepted": accepted, "total": len(cases)})
	}
}

// checkIdentity compares which parameters are refused with what the named model
// refuses. It costs next to nothing and tells model generations apart.
func (r *run) checkIdentity(ctx context.Context, check *Check) {
	if r.traits.version == 0 {
		check.conclude(StatusSkip, "The model name does not tell its version")
		return
	}
	version, family := r.traits.version, r.traits.family
	newest := family == "fable" || family == "mythos" || (version >= 55 && family != "haiku")
	tool := map[string]any{"name": "note", "description": "Keeps a note.", "input_schema": map[string]any{"type": "object", "properties": map[string]any{}}}
	cases := []struct {
		name    string
		refused bool
		body    map[string]any
	}{
		{"assistant prefill", version >= 46, map[string]any{"messages": []any{userMessage("Say ok."), map[string]any{"role": "assistant", "content": "o"}}}},
		{"temperature: 0.5", r.traits.fixedSampling(), map[string]any{"temperature": 0.5}},
		{"top_k: 10", r.traits.fixedSampling(), map[string]any{"top_k": 10}},
		{"thinking.budget_tokens: 1024", r.traits.fixedSampling() || version < 37, map[string]any{"max_tokens": 1100, "thinking": map[string]any{"type": "enabled", "budget_tokens": 1024}}},
		{"thinking: adaptive", version < 46, map[string]any{"max_tokens": 1100, "thinking": map[string]any{"type": "adaptive"}}},
		{"thinking: disabled", newest, map[string]any{"thinking": map[string]any{"type": "disabled"}}},
		{"tool_choice: any", newest && version != 50, map[string]any{"max_tokens": 200, "tools": []any{tool}, "tool_choice": map[string]any{"type": "any"}}},
	}
	results := make([]*Exchange, len(cases))
	var wg sync.WaitGroup
	for i, param := range cases {
		wg.Go(func() {
			body := map[string]any{"max_tokens": 16, "messages": []any{userMessage("Say ok.")}}
			maps.Copy(body, param.body)
			results[i] = r.ask(ctx, check, request{label: param.name, body: body})
		})
	}
	wg.Wait()
	accepted, refusals := 0, 0
	for i, x := range results {
		item := Item{Name: cases[i].name, Status: StatusUnknown, Expected: "HTTP 200", Actual: x.outcome()}
		refused := x.Status == http.StatusBadRequest
		if cases[i].refused {
			refusals++
			item.Expected = "HTTP 400"
			if x.answered {
				accepted++
			}
		}
		switch {
		case !x.answered && !refused:
		case refused == cases[i].refused:
			item.Status = StatusPass
		case refused:
			// Another generation refuses what this one takes.
			item.Status = StatusFail
		default:
			item.Status = r.tolerance()
		}
		check.Items = append(check.Items, item)
	}
	check.judge()
	switch {
	case refusals > 1 && accepted == refusals:
		check.conclude(StatusFail, "Nothing that {{model}} refuses was refused: another model answers", map[string]any{"model": r.target.Model})
		check.scoreCap = 70
	case check.Status == StatusPass:
		check.conclude(StatusPass, "All {{total}} parameters behave like {{model}}", map[string]any{"total": len(check.Items), "model": r.target.Model})
	}
}

// knownBetas are beta headers the API accepts with any request.
var knownBetas = []string{
	"interleaved-thinking-2025-05-14", "fine-grained-tool-streaming-2025-05-14", "token-efficient-tools-2025-02-19", "output-128k-2025-02-19",
	"prompt-caching-2024-07-31", "extended-cache-ttl-2025-04-11", "pdfs-2024-09-25", "token-counting-2024-11-01", "message-batches-2024-09-24",
	"context-management-2025-06-27", "effort-2025-11-24", "structured-outputs-2025-11-13", "files-api-2025-04-14", "code-execution-2025-08-25", "mcp-client-2025-11-20",
}

func (r *run) checkBetas(ctx context.Context, check *Check) {
	betas := append(slices.Clone(knownBetas), "quality-probe-"+strings.ToLower(nonce()))
	results := make([]*Exchange, len(betas))
	var wg sync.WaitGroup
	for i, beta := range betas {
		wg.Go(func() {
			results[i] = r.ask(ctx, check, request{label: beta, beta: beta, body: map[string]any{"max_tokens": 1, "messages": []any{userMessage("Hi")}}})
		})
	}
	wg.Wait()
	accepted := 0
	for i, x := range results {
		refused := x.Status == http.StatusBadRequest
		invented := i == len(knownBetas)
		item := Item{Name: betas[i], Status: StatusUnknown, Expected: "HTTP 200", Actual: x.outcome()}
		if invented {
			item.Name, item.Expected = "Invented beta is refused", "HTTP 400"
		} else if x.answered {
			accepted++
		}
		switch {
		case !x.answered && !refused:
		case refused == invented:
			item.Status = StatusPass
		default:
			item.Status = r.tolerance()
		}
		check.Items = append(check.Items, item)
	}
	check.judge()
	params := map[string]any{"accepted": accepted, "total": len(knownBetas)}
	switch {
	case results[len(knownBetas)].answered:
		check.conclude(check.Status, "{{accepted}} of {{total}} betas accepted, and an invented one too: the header is not forwarded", params)
	case check.Status != StatusUnknown:
		check.conclude(check.Status, "{{accepted}} of {{total}} betas accepted, an invented one refused", params)
	}
}
