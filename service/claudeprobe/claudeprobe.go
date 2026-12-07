// Package claudeprobe measures whether a Claude endpoint is what it claims to
// be. It sends a fixed catalog of probes straight to the endpoint and scores
// only the ones that gave a conclusive answer: rate limits, timeouts and
// refusals lower the coverage, never the score.
package claudeprobe

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
)

type Status string

const (
	StatusPass    Status = "pass"
	StatusWarn    Status = "warn"
	StatusFail    Status = "fail"
	StatusUnknown Status = "unknown" // ran without a conclusive answer
	StatusSkip    Status = "skip"    // does not apply to this model or profile
)

// Target is the Claude endpoint under test.
type Target struct {
	Client     *http.Client
	Endpoint   string // full /v1/messages URL
	Header     http.Header
	Secret     string // credential, removed from all evidence
	Model      string
	Models     []string // every Claude model to check for availability
	Full       bool
	RetryDelay time.Duration
}

// Check is one catalog entry and, once it has run, its result.
type Check struct {
	ID       string          `json:"id"`
	Domain   string          `json:"domain"`
	Weight   int             `json:"weight"`
	Status   Status          `json:"status"`
	Summary  *common.Message `json:"summary,omitempty"`
	Metrics  map[string]any  `json:"metrics,omitempty"`
	Evidence []*Exchange     `json:"evidence,omitempty"`

	scoreCap int
}

type Event struct {
	Type   string  `json:"type"` // start, running, check or done
	ID     string  `json:"id,omitempty"`
	Checks []Check `json:"checks,omitempty"`
	Check  *Check  `json:"check,omitempty"`
	Report *Report `json:"report,omitempty"`
}

// catalog lists the checks in display order. The weights add up to 100.
var catalog = []Check{
	{ID: "connect", Domain: "protocol", Weight: 4},
	{ID: "stream", Domain: "protocol", Weight: 4},
	{ID: "models", Domain: "protocol", Weight: 4},
	{ID: "injection", Domain: "authenticity", Weight: 10},
	{ID: "shell", Domain: "authenticity", Weight: 6},
	{ID: "origin", Domain: "authenticity", Weight: 4},
	{ID: "sig_fresh", Domain: "signature", Weight: 10},
	{ID: "sig_verify", Domain: "signature", Weight: 12},
	{ID: "sig_binding", Domain: "signature", Weight: 6},
	{ID: "tokenizer", Domain: "billing", Weight: 5},
	{ID: "cache", Domain: "billing", Weight: 6},
	{ID: "usage", Domain: "billing", Weight: 3},
	{ID: "tools", Domain: "tooling", Weight: 4},
	{ID: "system", Domain: "tooling", Weight: 4},
	{ID: "params", Domain: "tooling", Weight: 2},
	{ID: "iq", Domain: "intelligence", Weight: 10},
	{ID: "context", Domain: "intelligence", Weight: 3},
	{ID: "perf", Domain: "intelligence", Weight: 3},
}

var fullOnlyChecks = []string{"models", "sig_binding", "tokenizer", "cache", "usage", "system", "params", "context"}

// maxConcurrentRequests keeps a run from looking like an attack to the upstream
// and from tripping its rate limit.
const maxConcurrentRequests = 3

type run struct {
	target    Target
	traits    traits
	questions []question
	thinking  map[string]any
	startedAt time.Time
	slots     chan struct{}

	mu        sync.Mutex
	emit      func(Event)
	checks    map[string]*Check
	exchanges []*Exchange
	throttled int
	models    []ModelResult
}

// Run tests the target and reports progress through emit, which is never called
// concurrently. Canceling ctx ends the run early.
func Run(ctx context.Context, target Target, emit func(Event)) *Report {
	return newRun(target, emit).execute(ctx)
}

func newRun(target Target, emit func(Event)) *run {
	r := &run{
		target:    target,
		traits:    traitsOf(target.Model),
		startedAt: time.Now(),
		slots:     make(chan struct{}, maxConcurrentRequests),
		emit:      emit,
		checks:    make(map[string]*Check, len(catalog)),
	}
	r.questions = newQuestions()
	if !target.Full {
		r.questions = r.questions[:5]
	}
	for _, entry := range catalog {
		r.checks[entry.ID] = &entry
	}
	return r
}

func (r *run) execute(ctx context.Context) *Report {
	r.emit(Event{Type: "start", Checks: catalog})
	r.run(ctx, "connect", r.checkConnect)
	if r.checks["connect"].Status == StatusFail {
		report := r.report()
		r.emit(Event{Type: "done", Report: report})
		return report
	}

	var wg sync.WaitGroup
	for _, probe := range []struct {
		id  string
		run func(context.Context, *Check)
	}{
		{"stream", r.checkStream},
		{"injection", r.checkInjection},
		{"shell", r.checkShell},
		{"tools", r.checkTools},
		{"tokenizer", r.checkTokenizer},
		{"cache", r.checkCache},
		{"system", r.checkSystem},
		{"params", r.checkParams},
		{"iq", r.checkIQ},
		{"context", r.checkContext},
		{"models", r.checkModels},
	} {
		wg.Go(func() { r.run(ctx, probe.id, probe.run) })
	}
	wg.Go(func() { r.checkThinking(ctx) })
	wg.Wait()

	// These read what the other probes collected.
	r.run(ctx, "usage", r.checkUsage)
	r.run(ctx, "origin", r.checkOrigin)
	r.run(ctx, "perf", r.checkPerf)

	report := r.report()
	r.emit(Event{Type: "done", Report: report})
	return report
}

func (r *run) run(ctx context.Context, id string, probe func(context.Context, *Check)) {
	check := r.begin(id)
	defer r.finish(check)
	if check.Status == "" {
		probe(ctx, check)
	}
}

func (r *run) begin(id string) *Check {
	check := r.checks[id]
	if !r.target.Full && slices.Contains(fullOnlyChecks, id) {
		check.conclude(StatusSkip, "Not part of the quick scan")
		return check
	}
	r.send(Event{Type: "running", ID: id})
	return check
}

// finish reports a check. It is deferred, so a probe that panics on an odd
// reply ends as inconclusive instead of taking the gateway down.
func (r *run) finish(check *Check) {
	if reason := recover(); reason != nil {
		common.SysError(common.LogText("claude probe %s panicked: %v", check.ID, reason))
		check.Status = ""
	}
	if check.Status == "" {
		check.conclude(StatusUnknown, "No conclusive answer")
	}
	r.send(Event{Type: "check", Check: check})
}

func (r *run) send(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emit(event)
}

func (c *Check) conclude(status Status, key string, params ...map[string]any) {
	c.Status = status
	c.Summary = common.NewMessage(key, params...)
}

// inconclusive records why a probe request could not answer the question.
func (c *Check) inconclusive(x *Exchange) {
	if x.Status == 0 {
		c.conclude(StatusUnknown, "Request failed: {{error}}", map[string]any{"error": x.Error})
		return
	}
	c.conclude(StatusUnknown, "Upstream returned HTTP {{status}}: {{error}}", map[string]any{"status": x.Status, "error": x.Error})
}

func (c *Check) metric(name string, value any) {
	if c.Metrics == nil {
		c.Metrics = map[string]any{}
	}
	c.Metrics[name] = value
}

func userMessage(content any) map[string]any {
	return map[string]any{"role": "user", "content": content}
}

func containsAny(text string, needles ...string) string {
	text = strings.ToLower(text)
	for _, needle := range needles {
		if strings.Contains(text, strings.ToLower(needle)) {
			return needle
		}
	}
	return ""
}
