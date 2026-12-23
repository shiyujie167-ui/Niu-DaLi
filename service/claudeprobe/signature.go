package claudeprobe

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// thinkingBindingBeta makes the API report why it dropped a replayed thinking block.
const thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

// decryptedTokenGap is the smallest input difference that counts as hidden
// thinking: well above the noise between two otherwise equal requests.
const decryptedTokenGap = 16

// readTokenGap is the input difference that shows that 150 words added to the
// thinking text were read as plain text.
const readTokenGap = 60

// signatureAge is how old the signature of a new reply can be. It allows for a
// gateway clock that is a little off.
const signatureAge = 10 * time.Minute

// SignatureState is what one signed turn proved to be.
type SignatureState string

const (
	SignatureFresh    SignatureState = "fresh"    // new, accepted when replayed, and the upstream verifies
	SignatureUnproven SignatureState = "unproven" // new and accepted, by an upstream that does not verify
	SignatureReused   SignatureState = "reused"   // made for another request, conversation or model
	SignatureBad      SignatureState = "bad"      // refused when replayed unchanged
	SignatureMissing  SignatureState = "missing"  // thinking without a signature
	SignatureUnknown  SignatureState = "unknown"  // no turn to judge
)

const signedElsewhere = "Signed for another model"

// SignatureSample is one entry of the signature ledger.
type SignatureSample struct {
	Name      string         `json:"name"` // web console message key
	State     SignatureState `json:"state"`
	Reason    string         `json:"reason"` // web console message key
	Retried   bool           `json:"retried,omitempty"`
	Signature *Signature     `json:"signature,omitempty"`

	turn   *minted
	honest *Exchange
}

// Forgery is one bad signature sent to find out whether the upstream verifies.
type Forgery struct {
	Name        string `json:"name"`    // web console message key
	Outcome     string `json:"outcome"` // refused, stripped, accepted or unknown
	Status      int    `json:"status"`
	InputTokens int    `json:"input_tokens,omitempty"`
}

// minted is an assistant turn that holds a signed thinking block and a tool call.
type minted struct {
	prompt    string
	system    string
	content   []map[string]any
	signature string
	style     reasoningStyle
	received  time.Time
}

// checkSignatures runs the signature checks, which share their turns.
func (r *run) checkSignatures(ctx context.Context) {
	fresh := r.begin("sig_fresh")
	if fresh == nil {
		return
	}
	defer r.finish(fresh)
	verify, binding, fields := r.begin("sig_verify"), r.begin("sig_binding"), r.begin("sig_fields")
	defer r.finish(verify)
	defer r.finish(binding)
	defer r.finish(fields)
	official := r.begin("sig_official")
	if official != nil {
		defer r.finish(official)
	} else {
		official = &Check{}
	}
	if !r.traits.supportsThinking() {
		for _, check := range []*Check{fresh, verify, binding, fields, official} {
			check.conclude(StatusSkip, "This model has no extended thinking")
		}
		return
	}

	samples := r.collectSamples(ctx, fresh)
	judgeFields(fields, samples)
	var chosen *SignatureSample
	for _, sample := range samples {
		if sample.State == SignatureUnproven {
			chosen = sample
			break
		}
	}
	if chosen == nil {
		verify.conclude(StatusUnknown, "No usable signature to verify")
		if slices.ContainsFunc(samples, func(sample *SignatureSample) bool { return sample.State == SignatureBad }) {
			verify.conclude(StatusFail, "The upstream rejected signatures it had just issued")
		}
	} else if r.verifySignature(ctx, verify, chosen) {
		for _, sample := range samples {
			if sample.State == SignatureUnproven {
				sample.State, sample.Reason = SignatureFresh, "New, accepted when replayed, and verified upstream"
			}
		}
	}
	judgeSamples(fresh, samples)

	switch {
	case !r.traits.bindsThinking():
		binding.conclude(StatusSkip, "This model does not bind thinking to the conversation")
	case chosen == nil:
		binding.conclude(StatusUnknown, "No usable signature to verify")
	default:
		r.verifyBinding(ctx, binding)
	}
	if r.target.Official == nil {
		return
	}
	if chosen == nil {
		official.conclude(StatusUnknown, "No usable signature to verify")
		return
	}
	r.replayOfficially(ctx, official, chosen.turn)
}

// collectSamples fills the signature ledger. Each sample is a new conversation,
// because repeats can be pinned to one account, except the second: it repeats
// the first request, which a cache would answer with the same signature.
func (r *run) collectSamples(ctx context.Context, check *Check) []*SignatureSample {
	samples := []*SignatureSample{{Name: "First request"}, {Name: "Same request again"}, {Name: "Streamed request"}}
	if r.target.Options.Strict {
		samples = append(samples, &SignatureSample{Name: "New conversation"}, &SignatureSample{Name: "New conversation"})
	}
	repeated := signedPrompt()
	var wg sync.WaitGroup
	for i, sample := range samples {
		wg.Go(func() {
			prompt := repeated
			if i > 1 {
				prompt = signedPrompt()
			}
			r.mint(ctx, check, sample, prompt, sample.Name == "Streamed request")
			if sample.turn == nil {
				return
			}
			sample.honest = r.replay(ctx, check, "untouched replay", sample.turn, sample.turn.content, "")
			if rejectsSignature(sample.honest) {
				sample.Retried = true
				sample.honest = r.replay(ctx, check, "untouched replay, again", sample.turn, sample.turn.content, "")
			}
		})
	}
	wg.Wait()

	for i, sample := range samples {
		if sample.turn == nil {
			continue
		}
		for _, earlier := range samples[:i] {
			if earlier.Signature != nil && sample.Signature.sameAs(earlier.Signature) {
				sample.Signature.Repeated = true
			}
		}
		switch {
		case sample.Signature.Repeated:
			sample.State, sample.Reason = SignatureReused, "The same signature came back for another request"
		case sample.Signature.Model != "" && !sameModel(r.target.Model, sample.Signature.Model):
			sample.State, sample.Reason = SignatureReused, signedElsewhere
		case sample.Signature.SignedAt > 0 && sample.turn.received.Sub(time.Unix(sample.Signature.SignedAt, 0)).Abs() > signatureAge:
			sample.State, sample.Reason = SignatureReused, "Not signed when the reply was made"
		case rejectsSignature(sample.honest):
			sample.State, sample.Reason = SignatureBad, "Refused when replayed unchanged"
		case !sample.honest.answered:
			sample.State, sample.Reason = SignatureUnknown, "The replay got no answer"
		default:
			sample.State, sample.Reason = SignatureUnproven, "New and accepted when replayed, but the upstream was not seen to verify"
		}
	}
	return samples
}

// signingEffort makes every model think, which the newest ones otherwise skip.
func (o Options) signingEffort() string {
	if o.Effort == "xhigh" || o.Effort == "max" {
		return o.Effort
	}
	return "high"
}

func signedPrompt() string {
	puzzle, _ := boxPuzzle()
	return "Case " + nonce() + ". " + puzzle + "\nThink it through, then report the box by calling submit_answer. Do not answer in text."
}

// mint asks for a signed turn and records in the sample why there is none.
func (r *run) mint(ctx context.Context, check *Check, sample *SignatureSample, prompt string, stream bool) {
	sample.State = SignatureUnknown
	for range 2 {
		body := signedTurnBody("", []map[string]any{userMessage(prompt)})
		body["stream"] = stream
		x, style := r.reason(ctx, check, request{label: "signed turn", body: body, effort: r.target.Options.signingEffort()})
		if !x.answered {
			sample.Reason = "The request got no answer"
			return
		}
		block := x.reply.block("thinking")
		if block == nil {
			sample.Reason = "The model returned no thinking block"
			continue
		}
		signature, _ := block["signature"].(string)
		if signature == "" {
			sample.State, sample.Reason = SignatureMissing, "The thinking block has no signature"
			return
		}
		if x.reply.block("tool_use") == nil {
			sample.Reason = "The model did not call the test tool"
			continue
		}
		sample.Signature = decodeSignature(signature)
		sample.Signature.Matches = sample.Signature.compare(signedRequest{
			model: r.target.Model, messageID: x.reply.ID, sent: x.sent, received: x.received(), deviation: r.tolerance(),
		})
		sample.turn = &minted{prompt: prompt, content: x.reply.Content, signature: signature, style: style, received: time.Now()}
		return
	}
}

func signedTurnBody(system string, messages []map[string]any) map[string]any {
	body := map[string]any{
		"max_tokens": 16000,
		"tools": []any{map[string]any{
			"name":        "submit_answer",
			"description": "Reports the final answer.",
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"box": map[string]any{"type": "string", "enum": []string{"A", "B", "C", "D"}}},
				"required":   []string{"box"},
			},
		}},
		"messages": messages,
	}
	if system != "" {
		body["system"] = system
	}
	return body
}

// continuation is the request that follows a minted turn's tool call.
func (m *minted) continuation(content []map[string]any) map[string]any {
	results := []any{}
	for _, block := range content {
		if block["type"] == "tool_use" {
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": block["id"], "content": "Recorded. Reply with the single word done."})
		}
	}
	body := signedTurnBody(m.system, []map[string]any{userMessage(m.prompt), {"role": "assistant", "content": content}, userMessage(results)})
	m.style.apply(body)
	return body
}

func (r *run) replay(ctx context.Context, check *Check, label string, turn *minted, content []map[string]any, binding string) *Exchange {
	return r.ask(ctx, check, request{label: label, body: turn.continuation(content), binding: binding})
}

// judgeSamples concludes from the ledger. One proven reuse or missing signature
// is enough to fail.
func judgeSamples(check *Check, samples []*SignatureSample) {
	counts := map[SignatureState]int{}
	retried, foreign, signer := 0, 0, ""
	for _, sample := range samples {
		if sample.Reason == signedElsewhere {
			foreign++
			signer = sample.Signature.Model
		}
		counts[sample.State]++
		if sample.Retried && sample.State == SignatureFresh {
			retried++
		}
		status := StatusFail
		switch sample.State {
		case SignatureFresh:
			status = StatusPass
		case SignatureUnproven:
			status = StatusWarn
		case SignatureUnknown:
			status = StatusUnknown
		}
		digest := ""
		if sample.Signature != nil {
			digest = fmt.Sprintf("%s · %d bytes", sample.Signature.Digest, sample.Signature.Bytes)
			if sample.Signature.Model != "" {
				digest += " · " + sample.Signature.Model
			}
		}
		check.Items = append(check.Items, Item{Name: sample.Name, Status: status, Actual: digest})
	}
	check.metric("samples", samples)
	check.metric("states", counts)

	total := len(samples) - counts[SignatureUnknown]
	params := map[string]any{"total": total}
	count := func(state SignatureState) map[string]any {
		return map[string]any{"total": total, "count": counts[state]}
	}
	switch {
	case total == 0:
		check.conclude(StatusUnknown, "No signed turn to judge: {{reason}}", map[string]any{"reason": samples[0].Reason})
	case counts[SignatureMissing] > 0:
		check.conclude(StatusFail, "{{count}} of {{total}} thinking blocks have no signature", count(SignatureMissing))
		check.scoreCap = 40
	case foreign > 0:
		check.conclude(StatusFail, "{{count}} of {{total}} signatures come from another model: {{model}}", map[string]any{"count": foreign, "total": total, "model": signer})
		check.scoreCap = 40
	case counts[SignatureReused] > 0:
		check.conclude(StatusFail, "{{count}} of {{total}} signatures are reused", count(SignatureReused))
		check.scoreCap = 40
	case counts[SignatureBad] > 0:
		check.conclude(StatusFail, "{{count}} of {{total}} signatures are bad: refused when replayed unchanged", count(SignatureBad))
		check.scoreCap = redLine
		if counts[SignatureBad] == total {
			check.scoreCap = 40
		}
	case counts[SignatureUnproven] > 0:
		check.conclude(StatusWarn, "All {{total}} signatures are new, but nothing proves that they are genuine", params)
		check.scoreCap = 80
	case retried > 0:
		check.conclude(StatusWarn, "All {{total}} signatures are fresh, but some replays were refused at first", params)
	default:
		check.conclude(StatusPass, "All {{total}} signatures are fresh: new, replayable and verified", params)
	}
}

// verifySignature sends bad signatures in place of a good one. It reports
// whether that proved that the upstream can read the good one.
func (r *run) verifySignature(ctx context.Context, check *Check, sample *SignatureSample) bool {
	turn := sample.turn
	honest := sample.honest.reply.Usage.prompt()
	check.Evidence = append(check.Evidence, sample.honest)
	check.expect("Original signature", true, StatusFail, "HTTP 200", sample.honest.outcome())

	decoded := decodeBase64(turn.signature)
	forgeries := []struct{ name, signature string }{
		// The bit is in the encrypted field, where any change breaks the
		// authentication; other fields may be read without being checked.
		{"One bit flipped", forge(decoded, func(raw []byte) []byte { raw[sealedOffset(raw)] ^= 1; return raw })},
		{"Last byte changed", forge(decoded, func(raw []byte) []byte { raw[len(raw)-1] ^= 0x5a; raw[len(raw)-9] ^= 0x5a; return raw })},
		{"Cut in half", forge(decoded, func(raw []byte) []byte { return raw[:len(raw)/2] })},
		{"Random bytes", forge(decoded, func(raw []byte) []byte { _, _ = rand.Read(raw); return raw })},
		{"Empty signature", ""},
	}
	results := make([]Forgery, len(forgeries))
	var wg sync.WaitGroup
	for i, forgery := range forgeries {
		wg.Go(func() {
			x := r.replay(ctx, check, "bad signature: "+forgery.name, turn, editThinking(turn.content, func(block map[string]any) { block["signature"] = forgery.signature }), "")
			results[i] = Forgery{Name: forgery.name, Outcome: "unknown", Status: x.Status, InputTokens: x.reply.Usage.prompt()}
			switch {
			case x.Status == http.StatusBadRequest || rejectsSignature(x):
				results[i].Outcome = "refused"
			case x.answered && honest-results[i].InputTokens >= decryptedTokenGap:
				results[i].Outcome = "stripped"
			case x.answered:
				results[i].Outcome = "accepted"
			}
		})
	}
	var edited *Exchange
	wg.Go(func() {
		edited = r.replay(ctx, check, "edited thinking text", turn, editThinking(turn.content, func(block map[string]any) {
			text, _ := block["thinking"].(string)
			block["thinking"] = text + " " + words(150)
		}), "")
	})
	wg.Wait()

	counts := map[string]int{}
	hidden := 0
	emptyDropped := false
	for i, result := range results {
		if result.Outcome == "stripped" {
			hidden = max(hidden, honest-result.InputTokens)
		}
		status := map[string]Status{"refused": StatusPass, "stripped": r.tolerance(), "accepted": StatusFail}[result.Outcome]
		if status == "" {
			status = StatusUnknown
		}
		check.Items = append(check.Items, Item{Name: result.Name, Status: status, Expected: "HTTP 400", Actual: fmt.Sprintf("HTTP %d · %s", result.Status, result.Outcome)})
		// Relays often drop a thinking block that has no signature at all, as
		// clients do when they switch models. That tells nothing of the backend.
		if forgeries[i].signature == "" && result.Outcome == "stripped" {
			emptyDropped = true
			continue
		}
		counts[result.Outcome]++
	}
	check.metric("forgeries", results)
	total := counts["refused"] + counts["stripped"] + counts["accepted"]
	check.metric("refused", counts["refused"])
	check.metric("forged", total)

	// A genuine upstream reads the signature, so it refuses the edited text or
	// ignores it. One that reads the text instead never needed the signature.
	added := edited.reply.Usage.prompt() - honest
	readsText := edited.answered && added >= readTokenGap
	if edited.answered || rejectsSignature(edited) {
		check.expect("Edited thinking text", !readsText, StatusFail, fmt.Sprintf("HTTP 400, or < %d tokens more", readTokenGap), fmt.Sprintf("%s · %+d tokens", edited.outcome(), max(added, 0)))
	}

	params := map[string]any{"refused": counts["refused"], "stripped": counts["stripped"], "total": total, "tokens": hidden}
	switch {
	case total == 0:
		check.conclude(StatusUnknown, "No bad signature got an answer")
	case readsText:
		check.conclude(StatusFail, "Edited thinking is read as plain text: signatures are not verified")
		check.scoreCap = 45
	case counts["accepted"] == total:
		check.conclude(StatusFail, "None of {{total}} bad signatures was refused: nothing here verifies signatures", params)
		check.scoreCap = 70
	case counts["accepted"] > 0:
		// Only a backend that skips the check takes a forged signature, so some
		// requests reach one that the others do not.
		check.conclude(StatusFail, "Only {{refused}} of {{total}} bad signatures were refused: the backends behind this channel differ", params)
		return true
	case counts["stripped"] > 0:
		// A relay drops what the backend would refuse. The backend still reads
		// the original, which is all that authenticity asks for.
		check.relayed = true
		key := "Bad signatures are stripped instead of refused; the original one decrypts to {{tokens}} hidden tokens"
		if counts["refused"] > 0 {
			key = "{{stripped}} of {{total}} bad signatures are stripped instead of refused; the original one decrypts to {{tokens}} hidden tokens"
		}
		check.conclude(r.tolerance(), key, params)
		return true
	case emptyDropped:
		status := StatusPass
		if r.target.Options.Profile == ProfileOfficial {
			status = StatusFail
		}
		check.conclude(status, "All {{total}} forged signatures were refused; the empty one was dropped, as many relays do", params)
		return true
	default:
		check.conclude(StatusPass, "All {{total}} bad signatures were refused and the original accepted", params)
		return true
	}
	return false
}

// verifyBinding replays a turn unchanged and then in changed conversations. A
// genuine backend keeps the first and reports why it drops the others.
func (r *run) verifyBinding(ctx context.Context, check *Check) {
	turn := &minted{system: "You are the clerk of case office " + nonce() + "."}
	for range 2 {
		turn.prompt = signedPrompt()
		body := signedTurnBody(turn.system, []map[string]any{userMessage(turn.prompt)})
		x, style := r.reason(ctx, check, request{label: "signed turn with a system prompt", body: body, binding: "drop_block", effort: r.target.Options.signingEffort()})
		if !x.answered {
			check.inconclusive(x)
			return
		}
		if x.reply.block("thinking") != nil && x.reply.block("tool_use") != nil {
			turn.content, turn.style = x.reply.Content, style
			break
		}
	}
	if turn.content == nil {
		check.conclude(StatusUnknown, "The model returned no thinking block")
		return
	}

	honest := r.replay(ctx, check, "bound replay", turn, turn.content, "drop_block")
	if !honest.answered {
		check.inconclusive(honest)
		return
	}
	reported := string(honest.reply.InputTransformations)
	switch {
	case reported == "" || reported == "null":
		check.conclude(StatusUnknown, "The upstream does not report thinking binding")
		return
	case strings.Contains(reported, "model_binding_mismatch"):
		check.conclude(StatusFail, "The model was swapped between two turns of one conversation")
		check.scoreCap = 40
	case strings.Contains(reported, "prefix_binding_mismatch"):
		check.conclude(StatusFail, "The context was changed on the way: the prompt is not forwarded as sent")
		check.scoreCap = 70
	case strings.Contains(reported, "organization_binding_mismatch"):
		check.conclude(r.tolerance(), "One conversation was spread over several upstream accounts")
	}
	check.expect("Same system prompt, tools and messages", check.Status == "", StatusFail, "[]", reported)
	if check.Status != "" {
		return
	}

	impostor := false
	weaker := r.traits.weakerModel()
	if weaker != "" {
		body := turn.continuation(turn.content)
		body["model"] = weaker
		x := r.ask(ctx, check, request{label: "replay to " + weaker, body: body, binding: "drop_block"})
		reported := string(x.reply.InputTransformations)
		if x.answered && reported != "" && reported != "null" {
			impostor = !strings.Contains(reported, "_binding_mismatch")
			check.expect("Unreadable to a weaker model", !impostor, StatusFail, weaker+": model_binding_mismatch", reported)
		}
	}

	otherSystem, otherPrompt := *turn, *turn
	otherSystem.system += " Work quickly."
	otherPrompt.prompt = "Case " + nonce() + ". " + turn.prompt
	for _, changed := range []struct {
		name string
		turn *minted
	}{{"Changed system prompt", &otherSystem}, {"Changed first message", &otherPrompt}} {
		x := r.replay(ctx, check, changed.name, changed.turn, turn.content, "drop_block")
		if !x.answered {
			check.Items = append(check.Items, Item{Name: changed.name, Status: StatusUnknown, Expected: "prefix_binding_mismatch", Actual: x.outcome()})
			continue
		}
		reported := string(x.reply.InputTransformations)
		check.expect(changed.name, strings.Contains(reported, "prefix_binding_mismatch"), r.tolerance(), "prefix_binding_mismatch", reported)
	}
	if r.target.Options.Strict {
		x := r.replay(ctx, check, "changed system prompt, error mode", &otherSystem, turn.content, "error")
		check.expect("Changed system prompt in error mode", x.Status == http.StatusBadRequest, r.tolerance(), "HTTP 400", x.outcome())
	}
	check.judge()
	switch {
	case impostor:
		check.conclude(StatusFail, "{{weaker}} can read the thinking of {{model}}: a weaker model answers in its place", map[string]any{"weaker": weaker, "model": r.target.Model})
		check.scoreCap = 40
	case check.Status == StatusPass:
		check.conclude(StatusPass, "Thinking is bound to its conversation and the binding is enforced")
	}
}

// replayOfficially shows a turn of the target to Anthropic itself, which alone
// can read a genuine signature.
func (r *run) replayOfficially(ctx context.Context, check *Check, turn *minted) {
	honest := r.ask(ctx, check, request{label: "official replay", body: turn.continuation(turn.content), official: true})
	forged := r.ask(ctx, check, request{label: "official replay, bad signature", official: true, body: turn.continuation(editThinking(turn.content, func(block map[string]any) {
		block["signature"] = forge(decodeBase64(turn.signature), func(raw []byte) []byte { raw[len(raw)/2] ^= 1; return raw })
	}))})
	// The binding check runs after the signature was read, so its refusal is as
	// good as an acceptance.
	bound := honest.Status == http.StatusBadRequest && containsAny(honest.Error, "bound to", "binding") != ""
	check.expect("Original signature", honest.answered || bound, StatusFail, "HTTP 200", honest.outcome())
	check.expect("One bit flipped", rejectsSignature(forged), StatusUnknown, "HTTP 400", forged.outcome())
	switch {
	case !rejectsSignature(forged):
		check.inconclusive(forged)
		if forged.answered {
			check.conclude(StatusUnknown, "The official endpoint accepted a bad signature, so it is not Anthropic's")
		}
	case honest.answered || bound:
		check.conclude(StatusPass, "Anthropic accepted the signature")
	case rejectsSignature(honest):
		check.conclude(StatusFail, "Anthropic refused the signature: it is forged")
		check.scoreCap = 30
	default:
		check.inconclusive(honest)
	}
}

func editThinking(content []map[string]any, edit func(block map[string]any)) []map[string]any {
	edited := make([]map[string]any, len(content))
	for i, block := range content {
		edited[i] = maps.Clone(block)
		if block["type"] == "thinking" {
			edit(edited[i])
		}
	}
	return edited
}

// forge changes what a signature encodes: changing its base64 text could leave
// the decoded bytes intact.
func forge(decoded []byte, edit func(raw []byte) []byte) string {
	raw := append([]byte{}, decoded...)
	for len(raw) < 64 {
		raw = append(raw, 'x')
	}
	return base64.StdEncoding.EncodeToString(edit(raw))
}

func rejectsSignature(x *Exchange) bool {
	if x.answered || x.Status < 400 {
		return false
	}
	if containsAny(x.Error, "bound to") != "" {
		return false
	}
	return containsAny(x.Error, "signature") != "" || (containsAny(x.Error, "thinking") != "" && containsAny(x.Error, "invalid", "modified", "cannot be") != "")
}
