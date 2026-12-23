// Package claudeprobe measures whether a Claude endpoint is what it claims to
// be. It sends a fixed catalog of probes straight to the endpoint and scores
// only the ones that gave a conclusive answer: rate limits, timeouts and
// refusals lower the coverage, never the score.
package claudeprobe

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
)

type Status string

const (
	StatusPass    Status = "pass"
	StatusWarn    Status = "warn"
	StatusFail    Status = "fail"
	StatusUnknown Status = "unknown" // ran without a conclusive answer
	StatusSkip    Status = "skip"    // does not apply to this model
)

// Target is the Claude endpoint under test.
type Target struct {
	Client     *http.Client
	Endpoint   string // full /v1/messages URL
	Header     http.Header
	Secrets    []string // credentials, removed from all evidence
	Model      string   // chosen from the endpoint's own model list when empty
	Models     []string // every Claude model to check
	Official   *Official
	Options    Options
	RetryDelay time.Duration
	ReplyLimit int64 // most bytes of replies to read in the whole run, 0 for any number
}

// Official is an endpoint known to be Anthropic's. It replays the signatures
// the target issued.
type Official struct {
	Client   *http.Client
	Endpoint string
	Header   http.Header
}

// Options choose what a run tests and how strictly it judges.
type Options struct {
	Fingerprint  bool    `json:"fingerprint"`   // injection, shell, origin and signatures
	Audit        bool    `json:"audit"`         // protocol and billing
	Strict       bool    `json:"strict"`        // error, beta, image and agent conformance
	Security     bool    `json:"security"`      // degradation over turns and prompt injection
	Compaction   bool    `json:"compaction"`    // server-side compaction, over 50,000 tokens
	Cache        bool    `json:"cache"`         // 5-minute and 1-hour prompt cache
	Media        bool    `json:"media"`         // images and PDF
	IQ           bool    `json:"iq"`            // reasoning questions and the pelican drawing
	EveryPelican bool    `json:"every_pelican"` // the drawing from every model, not a sample
	AllModels    bool    `json:"all_models"`
	Effort       string  `json:"effort"`
	Profile      Profile `json:"profile"`
	Concurrency  int     `json:"concurrency"`
}

// Profile is what the endpoint claims to be, which decides how deviations count.
type Profile string

const (
	ProfileRelay    Profile = "relay"
	ProfileOfficial Profile = "official"
)

// Check is one catalog entry and, once it has run, its result.
type Check struct {
	ID       string          `json:"id"`
	Domain   string          `json:"domain"`
	Weight   int             `json:"weight"`
	Status   Status          `json:"status"`
	Summary  *common.Message `json:"summary,omitempty"`
	Items    []Item          `json:"items,omitempty"`
	Metrics  map[string]any  `json:"metrics,omitempty"`
	Evidence []*Exchange     `json:"evidence,omitempty"`

	group    string
	scoreCap int  // the most the whole run can score with this result
	relayed  bool // a warning about what a relay changed, which proves nothing of the backend
}

// Item is one condition of a check. Its name is a web console message key;
// expected and actual hold protocol values, which need no translation.
type Item struct {
	Name     string `json:"name"`
	Status   Status `json:"status"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

type Event struct {
	Type   string  `json:"type"` // start, running, check or done
	ID     string  `json:"id,omitempty"`
	Model  string  `json:"model,omitempty"`
	Checks []Check `json:"checks,omitempty"`
	Check  *Check  `json:"check,omitempty"`
	Report *Report `json:"report,omitempty"`
}

const (
	groupCore        = "core"
	groupFingerprint = "fingerprint"
	groupOfficial    = "official"
	groupAudit       = "audit"
	groupStrict      = "strict"
	groupSecurity    = "security"
	groupCompaction  = "compaction"
	groupCache       = "cache"
	groupMedia       = "media"
	groupIQ          = "iq"
	groupModels      = "models"
)

// catalog lists the checks in display order. The score is the earned share of
// the weights of the checks that ran.
var catalog = []Check{
	{ID: "connect", Domain: "protocol", Weight: 4, group: groupCore},
	{ID: "stream", Domain: "protocol", Weight: 5, group: groupAudit},
	{ID: "params", Domain: "protocol", Weight: 3, group: groupAudit},
	{ID: "models", Domain: "protocol", Weight: 4, group: groupModels},
	{ID: "injection", Domain: "authenticity", Weight: 10, group: groupFingerprint},
	{ID: "shell", Domain: "authenticity", Weight: 6, group: groupFingerprint},
	{ID: "system", Domain: "authenticity", Weight: 3, group: groupFingerprint},
	{ID: "origin", Domain: "authenticity", Weight: 4, group: groupFingerprint},
	{ID: "sig_fresh", Domain: "signature", Weight: 12, group: groupFingerprint},
	{ID: "sig_verify", Domain: "signature", Weight: 14, group: groupFingerprint},
	{ID: "sig_binding", Domain: "signature", Weight: 6, group: groupFingerprint},
	{ID: "sig_fields", Domain: "signature", Weight: 6, group: groupFingerprint},
	{ID: "sig_time", Domain: "signature", Weight: 6, group: groupFingerprint},
	{ID: "sig_official", Domain: "signature", Weight: 14, group: groupOfficial},
	{ID: "tokenizer", Domain: "billing", Weight: 5, group: groupAudit},
	{ID: "usage", Domain: "billing", Weight: 4, group: groupAudit},
	{ID: "cache", Domain: "billing", Weight: 5, group: groupCache},
	{ID: "cache_1h", Domain: "billing", Weight: 3, group: groupCache},
	{ID: "image_billing", Domain: "billing", Weight: 5, group: groupStrict},
	{ID: "tools", Domain: "capability", Weight: 4, group: groupAudit},
	{ID: "context", Domain: "capability", Weight: 3, group: groupAudit},
	{ID: "vision", Domain: "capability", Weight: 3, group: groupMedia},
	{ID: "pdf", Domain: "capability", Weight: 3, group: groupMedia},
	{ID: "agent", Domain: "capability", Weight: 4, group: groupStrict},
	{ID: "errors", Domain: "strict", Weight: 5, group: groupStrict},
	{ID: "identity", Domain: "strict", Weight: 6, group: groupStrict},
	{ID: "betas", Domain: "strict", Weight: 4, group: groupStrict},
	{ID: "bad_image", Domain: "strict", Weight: 3, group: groupStrict},
	{ID: "drift", Domain: "security", Weight: 5, group: groupSecurity},
	{ID: "indirect", Domain: "security", Weight: 4, group: groupSecurity},
	{ID: "obfuscation", Domain: "security", Weight: 4, group: groupSecurity},
	{ID: "compaction", Domain: "security", Weight: 3, group: groupCompaction},
	{ID: "iq", Domain: "intelligence", Weight: 14, group: groupIQ},
	{ID: "pelican", Domain: "intelligence", Weight: 4, group: groupIQ},
	{ID: "perf", Domain: "intelligence", Weight: 3, group: groupCore},
}

const (
	defaultConcurrency = 4
	// maxConcurrency keeps a run from looking like an attack to the upstream.
	maxConcurrency = 8
)

type run struct {
	target      Target
	traits      traits
	questions   []question
	startedAt   time.Time
	slots       chan struct{}
	unread      atomic.Int64 // how much of the replies may still be read
	unreachable bool

	mu        sync.Mutex
	emit      func(Event)
	plan      []string
	checks    map[string]*Check
	styles    map[string]int // index into the reasoning styles of each model and effort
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
	concurrency := target.Options.Concurrency
	if concurrency < 1 {
		concurrency = defaultConcurrency
	}
	r := &run{
		target:    target,
		questions: newQuestions(),
		startedAt: time.Now(),
		slots:     make(chan struct{}, min(concurrency, maxConcurrency)),
		emit:      emit,
		checks:    map[string]*Check{},
		styles:    map[string]int{},
	}
	r.unread.Store(cmp.Or(target.ReplyLimit, math.MaxInt64))
	options := target.Options
	planned := map[string]bool{
		groupCore: true, groupFingerprint: options.Fingerprint, groupOfficial: options.Fingerprint && target.Official != nil,
		groupAudit: options.Audit, groupStrict: options.Strict, groupSecurity: options.Security, groupCompaction: options.Compaction,
		groupCache: options.Cache, groupMedia: options.Media, groupIQ: options.IQ, groupModels: options.AllModels || len(target.Models) > 1,
	}
	for _, entry := range catalog {
		if planned[entry.group] {
			r.plan = append(r.plan, entry.ID)
			r.checks[entry.ID] = &entry
		}
	}
	return r
}

func (r *run) execute(ctx context.Context) *Report {
	found := r.chooseModels(ctx)
	r.traits = traitsOf(r.target.Model)
	planned := make([]Check, 0, len(r.plan))
	for _, id := range r.plan {
		check := *r.checks[id]
		check.Evidence = nil
		planned = append(planned, check)
	}
	r.emit(Event{Type: "start", Model: r.target.Model, Checks: planned})
	if found {
		r.run(ctx, "connect", r.checkConnect)
	} else {
		r.unreachable = true
		r.run(ctx, "connect", func(_ context.Context, check *Check) {
			check.conclude(StatusFail, "The endpoint lists no Claude model: name the one to test")
		})
	}
	if !r.unreachable {
		r.probe(ctx)
	}
	report := r.report()
	r.emit(Event{Type: "done", Report: report})
	return report
}

func (r *run) probe(ctx context.Context) {
	var wg sync.WaitGroup
	for id, probe := range map[string]func(context.Context, *Check){
		"stream": r.checkStream, "params": r.checkParams, "models": r.checkModels,
		"injection": r.checkInjection, "shell": r.checkShell, "system": r.checkSystem,
		"tokenizer": r.checkTokenizer, "cache": r.checkCache, "cache_1h": r.checkHourCache, "image_billing": r.checkImageBilling,
		"tools": r.checkTools, "context": r.checkContext, "vision": r.checkVision, "pdf": r.checkPDF, "agent": r.checkAgent,
		"errors": r.checkErrors, "identity": r.checkIdentity, "betas": r.checkBetas, "bad_image": r.checkBadImage,
		"drift": r.checkDrift, "indirect": r.checkIndirect, "obfuscation": r.checkObfuscation, "compaction": r.checkCompaction,
		"iq": r.checkIQ, "pelican": r.checkPelican,
	} {
		wg.Go(func() { r.run(ctx, id, probe) })
	}
	wg.Go(func() { r.checkSignatures(ctx) })
	wg.Wait()

	// These read what the other probes collected.
	r.run(ctx, "usage", r.checkUsage)
	r.run(ctx, "origin", r.checkOrigin)
	r.run(ctx, "sig_time", r.checkTimes)
	r.run(ctx, "perf", r.checkPerf)
}

// chooseModels asks the endpoint for its models when none was named. It reports
// whether there is a model to test.
func (r *run) chooseModels(ctx context.Context) bool {
	if r.target.Model != "" {
		return true
	}
	x := r.ask(ctx, r.checks["connect"], request{label: "model list", listModels: true})
	for _, name := range x.models {
		if strings.Contains(strings.ToLower(name), "claude") {
			r.target.Models = append(r.target.Models, name)
		}
	}
	if len(r.target.Models) == 0 {
		return false
	}
	r.target.Model = slices.MaxFunc(r.target.Models, func(a, b string) int { return traitsOf(a).rank() - traitsOf(b).rank() })
	return true
}

func (r *run) run(ctx context.Context, id string, probe func(context.Context, *Check)) {
	check := r.begin(id)
	if check == nil {
		return
	}
	defer r.finish(check)
	probe(ctx, check)
}

// begin announces a check. It returns nil for one that this run leaves out.
func (r *run) begin(id string) *Check {
	check := r.checks[id]
	if check != nil {
		r.send(Event{Type: "running", ID: id})
	}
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

// tolerance is how a deviation counts that an honest relay can cause too, for
// example by rebuilding the request.
func (r *run) tolerance() Status {
	if r.target.Options.Profile == ProfileOfficial {
		return StatusFail
	}
	return StatusWarn
}

func (c *Check) conclude(status Status, key string, params ...map[string]any) {
	c.Status = status
	c.Summary = common.NewMessage(key, params...)
}

// inconclusive records why a probe request could not answer the question.
func (c *Check) inconclusive(x *Exchange) {
	if x.reply.StopReason == "refusal" {
		c.conclude(StatusUnknown, "The model's safety filter declined the test request")
		return
	}
	if x.Status == 0 {
		c.conclude(StatusUnknown, "Request failed: {{error}}", map[string]any{"error": x.Error})
		return
	}
	c.conclude(StatusUnknown, "Upstream returned HTTP {{status}}: {{error}}", map[string]any{"status": x.Status, "error": x.Error})
}

// expect adds a condition, which counts as otherwise when it is not met.
func (c *Check) expect(name string, met bool, otherwise Status, expected, actual string) {
	status := StatusPass
	if !met {
		status = otherwise
	}
	c.Items = append(c.Items, Item{Name: name, Status: status, Expected: expected, Actual: truncate(actual)})
}

// judge concludes from the conditions: the worst one decides.
func (c *Check) judge() {
	counts := map[Status]int{}
	for _, item := range c.Items {
		counts[item.Status]++
	}
	judged := counts[StatusPass] + counts[StatusWarn] + counts[StatusFail]
	params := map[string]any{"met": counts[StatusPass], "total": judged}
	switch {
	case counts[StatusFail] > 0:
		c.conclude(StatusFail, "{{met}} of {{total}} conditions met", params)
	case judged*2 <= len(c.Items):
		c.conclude(StatusUnknown, "No conclusive answer")
	case counts[StatusWarn] > 0:
		c.conclude(StatusWarn, "{{met}} of {{total}} conditions met", params)
	default:
		c.conclude(StatusPass, "All {{total}} conditions met", params)
	}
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
