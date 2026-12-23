package claudeprobe

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

// What genuine signatures leave readable, as measured in December 2026 on the
// Anthropic API with Opus, Sonnet and Haiku from 4.5 to 5.6 and Fable 5 and 5.2,
// and on AWS Bedrock. Claude 5.0 and older write their model and signing time in
// the clear. Newer models encrypt both, and the fields next to them.
const (
	generationReadable  = "readable"
	generationEncrypted = "encrypted"

	cloudMarkPath      = "2.1.2"
	signedModelTwoPath = "2.1.19.1"

	// absentField stands for a field that a signature does not have.
	absentField = "–"
)

const (
	fieldAdded     = "Bytes added to the signature"
	fieldCloudMark = "f2: mark of a cloud platform"
	fieldModel     = "f6: model name"
	fieldModelTwo  = "f19: model name, repeated"
	fieldSignedAt  = "f21: signing time"
)

const (
	// clockSlack is how far apart the clocks of the gateway and of the upstream
	// may be.
	clockSlack = 5 * time.Second
	// signedEarly is how much earlier than the message id a signature can seem to
	// be made. Its time has whole seconds only.
	signedEarly = 2 * time.Second
	// maxClocks bounds the replies whose times are listed.
	maxClocks = 8
)

// signedRequest is the request that a signature came with. It has only a
// deviation for a pasted signature, which leaves nothing to compare some fields
// with.
type signedRequest struct {
	model     string
	messageID string
	sent      time.Time
	received  time.Time
	deviation Status // how a difference counts that a relay can cause
}

// generation is the signature format of a model, or empty for one that was not
// measured.
func (t traits) generation() string {
	switch {
	case !slices.Contains([]string{"opus", "sonnet", "haiku", "fable"}, t.family) || t.version < 45 || t.version > 56:
		return ""
	case t.version <= 50:
		return generationReadable
	}
	return generationEncrypted
}

// compare holds the fields of a signature against those of genuine ones. A field
// that the generation of the model encrypts is skipped.
func (s *Signature) compare(from signedRequest) []Item {
	if s.Format != "native" {
		return []Item{{Name: "Signature structure", Status: from.deviation, Expected: "protobuf, 2.2 = 12 bytes", Actual: s.Format}}
	}
	generation := cmp.Or(traitsOf(from.model).generation(), s.Generation)
	if generation != s.Generation {
		// No relay turns one format into the other.
		from.deviation = StatusFail
	}
	added := Item{Name: fieldAdded, Status: StatusPass, Expected: "0", Actual: fmt.Sprint(s.Added)}
	if s.Added > 0 {
		added.Status = from.deviation
	}
	formats, constants, unnumbered := []string{absentField, "2"}, []string{"0", "1"}, StatusPass
	if generation == generationEncrypted {
		formats, constants, unnumbered = []string{"4"}, []string{"1"}, from.deviation
	}
	items := []Item{
		added,
		s.fixedField("Field 1: format number", "1", unnumbered, from.deviation, formats...),
		s.cloudMark(from),
		s.fixedField("f3: fixed value", "2.1.3", from.deviation, from.deviation, "2"),
	}
	constant := s.fixedField("f7: fixed value", "2.1.7", from.deviation, from.deviation, constants...)
	kind := s.fixedField("f8: kind of block", "2.1.8", from.deviation, from.deviation, "thinking", "narration")
	if generation == generationEncrypted {
		return append(items, s.encryptedField(fieldModel, signedModelPath), constant, kind,
			s.encryptedField("f17: fixed value", "2.1.17"), s.encryptedField(fieldModelTwo, signedModelTwoPath),
			s.encryptedField(fieldSignedAt, signedAtPath), s.encryptedField("f22: fixed value", "2.1.22"))
	}
	// Bedrock and some accounts of Anthropic itself leave out f17 and f22. Other
	// backends leave out f19 and f21 as well, in signatures that Anthropic accepts.
	missing := StatusUnknown
	if generation != s.Generation {
		missing = StatusFail
	}
	return append(items, s.signedModel(from), constant, kind,
		s.fixedField("f17: fixed value", "2.1.17", missing, from.deviation, "1"), s.signedModelTwo(from),
		s.signingTime(from), s.fixedField("f22: fixed value", "2.1.22", missing, from.deviation, "2"))
}

// fixedField is a field that has one of a few values in every genuine signature.
func (s *Signature) fixedField(name, path string, missing, otherwise Status, values ...string) Item {
	actual, found := s.values[path]
	item := Item{Name: name, Status: otherwise, Expected: strings.Join(values, " / "), Actual: truncate(actual)}
	switch {
	case !found:
		item.Status, item.Actual = missing, absentField
	case slices.Contains(values, actual):
		item.Status = StatusPass
	}
	return item
}

// encryptedField is a field that newer models encrypt. One that is there to read
// was made up, or signed by an older model.
func (s *Signature) encryptedField(name, path string) Item {
	if actual, found := s.values[path]; found {
		return Item{Name: name, Status: StatusFail, Expected: absentField, Actual: truncate(actual)}
	}
	return Item{Name: name, Status: StatusSkip}
}

// cloudMark tells whether the signature comes from the platform that the message
// id names. Bedrock marks its signatures and Anthropic does not.
func (s *Signature) cloudMark(from signedRequest) Item {
	item := Item{Name: fieldCloudMark, Status: StatusUnknown, Actual: cmp.Or(s.values[cloudMarkPath], absentField)}
	switch platformOf(from.messageID) {
	case "Anthropic":
		item.Expected = absentField
	case "AWS Bedrock":
		item.Expected = "1"
	default:
		return item
	}
	item.Status = StatusPass
	if item.Actual != item.Expected {
		item.Status = from.deviation
	}
	return item
}

func (s *Signature) signedModel(from signedRequest) Item {
	item := Item{Name: fieldModel, Status: StatusPass, Expected: from.model, Actual: truncate(s.Model)}
	switch {
	case s.Model == "":
		item.Status, item.Actual = from.deviation, absentField
	case from.model == "":
		item.Status = StatusUnknown
	case !sameModel(from.model, s.Model):
		item.Status = StatusFail
	}
	return item
}

// absent judges a field that every signature of the Anthropic API has, but not
// those of other genuine backends. Only the official profile asks for the former.
func (from signedRequest) absent() Status {
	if from.deviation == StatusWarn {
		return StatusUnknown
	}
	return from.deviation
}

// signedModelTwo is the second place that names the model.
func (s *Signature) signedModelTwo(from signedRequest) Item {
	actual := s.values[signedModelTwoPath]
	item := Item{Name: fieldModelTwo, Status: StatusPass, Expected: cmp.Or(s.Model, from.model), Actual: truncate(actual)}
	switch {
	case actual == "" && s.values[cloudMarkPath] != "":
		item.Status, item.Actual = StatusUnknown, absentField
	case actual == "":
		item.Status, item.Actual = from.absent(), absentField
	case from.model != "" && !sameModel(from.model, actual):
		item.Status, item.Expected = StatusFail, from.model
	case s.Model != "" && !sameModel(s.Model, actual):
		item.Status = StatusFail
	}
	return item
}

func (s *Signature) signingTime(from signedRequest) Item {
	item := Item{Name: fieldSignedAt, Status: StatusUnknown, Actual: fmt.Sprint(s.SignedAt)}
	if s.SignedAt == 0 {
		item.Status, item.Actual = from.absent(), absentField
	}
	if from.sent.IsZero() {
		return item
	}
	item.Expected = fmt.Sprintf("%d … %d", from.sent.Unix(), from.received.Unix())
	if s.SignedAt > 0 {
		var times timeOffsets
		times.add(outsideOf(time.Unix(s.SignedAt, 0), from.sent, from.received))
		item.Status = times.status()
	}
	return item
}

// judgeFields concludes from the fields of all samples. A field counts once, by
// the sample in which it did worst.
func judgeFields(check *Check, samples []*SignatureSample) {
	severity := []Status{StatusSkip, StatusPass, StatusUnknown, StatusWarn, StatusFail}
	var generation, foreign string
	added, read := 0, 0
	seen := map[string][]string{}
	for _, sample := range samples {
		if sample.Signature == nil {
			continue
		}
		read++
		generation = sample.Signature.Generation
		added = max(added, sample.Signature.Added)
		for _, item := range sample.Signature.Matches {
			if item.Status == StatusFail && (item.Name == fieldModel || item.Name == fieldModelTwo) && item.Expected != absentField {
				foreign = item.Actual
			}
			if item.Actual != "" && !slices.Contains(seen[item.Name], item.Actual) {
				seen[item.Name] = append(seen[item.Name], item.Actual)
			}
			at := slices.IndexFunc(check.Items, func(known Item) bool { return known.Name == item.Name })
			if at < 0 {
				check.Items = append(check.Items, item)
			} else if slices.Index(severity, item.Status) > slices.Index(severity, check.Items[at].Status) {
				check.Items[at] = item
			}
		}
	}
	if read == 0 {
		check.conclude(StatusUnknown, "No signature to compare")
		return
	}

	counts := map[Status]int{}
	var missing []string
	relayed := true
	for i, item := range check.Items {
		counts[item.Status]++
		check.Items[i].Actual = truncate(strings.Join(seen[item.Name], ", "))
		if item.Status == StatusUnknown && item.Actual == absentField {
			label, _, _ := strings.Cut(item.Name, ":")
			missing = append(missing, label)
		}
		if item.Status == StatusWarn && item.Name != fieldAdded && item.Name != fieldCloudMark {
			relayed = false
		}
	}
	check.metric("generation", generation)
	params := map[string]any{"met": counts[StatusPass], "total": counts[StatusPass] + counts[StatusWarn] + counts[StatusFail], "count": added, "model": foreign, "fields": strings.Join(missing, ", ")}
	switch {
	case foreign != "":
		check.conclude(StatusFail, "The signature names another model: {{model}}", params)
		check.scoreCap = redLine
	case counts[StatusFail] > 0:
		check.conclude(StatusFail, "Only {{met}} of {{total}} fields match genuine signatures of this model", params)
	case counts[StatusWarn] > 0 && relayed && added > 0:
		check.relayed = true
		check.conclude(StatusWarn, "The fields match, but a relay added {{count}} bytes to the signature", params)
	case counts[StatusWarn] > 0:
		check.relayed = relayed
		check.conclude(StatusWarn, "Only {{met}} of {{total}} fields match genuine signatures of this model", params)
	case generation == generationEncrypted:
		check.conclude(StatusPass, "All {{total}} readable fields match. This model encrypts f6, f17, f19, f21 and f22", params)
	case len(missing) > 0:
		check.conclude(StatusPass, "All {{total}} fields that can be compared match. Not in the signature: {{fields}}", params)
	default:
		check.conclude(StatusPass, "All {{total}} fields match genuine signatures, f17, f19 and f21 among them", params)
	}
}

// Clock is when a reply says that it was made, next to when it was asked for.
// All times are Unix milliseconds.
type Clock struct {
	Name       string `json:"name"`
	SentAt     int64  `json:"sent_at"`
	MessageAt  int64  `json:"message_at,omitempty"` // in the message id
	SignedAt   int64  `json:"signed_at,omitempty"`  // in f21 of the signature
	ReceivedAt int64  `json:"received_at"`
	Status     Status `json:"status"`
}

// timeOffsets collects how far times lie outside of their requests.
type timeOffsets struct {
	count int
	off   int
	worst time.Duration
}

func (o *timeOffsets) add(offset time.Duration) {
	o.count++
	if offset.Abs() > clockSlack {
		o.off++
	}
	if offset.Abs() > o.worst.Abs() {
		o.worst = offset
	}
}

// text is the worst offset, with its direction.
func (o *timeOffsets) text() string {
	if o.worst.Abs() < 50*time.Millisecond {
		return "0 s"
	}
	return fmt.Sprintf("%+.1f s", o.worst.Seconds())
}

// status allows for a gateway clock that is a little off, which moves all times.
func (o *timeOffsets) status() Status {
	switch {
	case o.off == 0:
		return StatusPass
	case o.worst.Abs() > signatureAge:
		return StatusFail
	}
	return StatusWarn
}

// outsideOf is how long before (negative) or after a request a time lies, and 0
// for a time within the request.
func outsideOf(at, sent, received time.Time) time.Duration {
	switch {
	case at.Before(sent):
		return at.Sub(sent)
	case at.After(received):
		return at.Sub(received)
	}
	return 0
}

const base58Digits = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// mintedAt reads the time in an id of Anthropic, such as msg_01… or req_01…. What
// follows the 01 is a version 7 UUID in base 58, which starts with its time in
// milliseconds. It reports false for an id that was made up.
func mintedAt(id string) (time.Time, bool) {
	digits, found := strings.CutPrefix(id[strings.LastIndex(id, "_")+1:], "01")
	if !found || len(digits) != 22 {
		return time.Time{}, false
	}
	number, base := new(big.Int), big.NewInt(int64(len(base58Digits)))
	for _, digit := range digits {
		value := strings.IndexRune(base58Digits, digit)
		if value < 0 {
			return time.Time{}, false
		}
		number.Add(number.Mul(number, base), big.NewInt(int64(value)))
	}
	if number.BitLen() > 128 {
		return time.Time{}, false
	}
	uuid := number.FillBytes(make([]byte, 16))
	if uuid[6]>>4 != 7 || uuid[8]>>6 != 2 {
		return time.Time{}, false
	}
	return time.UnixMilli(new(big.Int).Rsh(number, 80).Int64()), true
}

// checkTimes compares the times that replies carry with when they were asked
// for. It costs no requests.
func (r *run) checkTimes(_ context.Context, check *Check) {
	var messages, signatures timeOffsets
	var clocks []Clock
	native, requests, strayed := 0, 0, 0
	madeUp, madeUpRequest := "", ""
	var early, apart time.Duration // the furthest a signature was ahead of its message id, and a request id from it
	for _, x := range r.exchanges {
		if x.official || !x.answered || x.reply.ID == "" {
			continue
		}
		clock := Clock{Name: x.Label, SentAt: x.sent.UnixMilli(), ReceivedAt: x.received().UnixMilli(), Status: StatusPass}
		created, dated := mintedAt(x.reply.ID)
		if platformOf(x.reply.ID) == "Anthropic" {
			native++
			if !dated {
				madeUp = x.reply.ID
				strayed++
				clock.Status = r.tolerance()
			}
		}
		if dated {
			offset := outsideOf(created, x.sent, x.received())
			messages.add(offset)
			clock.MessageAt = created.UnixMilli()
			if offset.Abs() > clockSlack {
				clock.Status = StatusFail
			}
			if id := x.Headers["request-id"]; nativeRequestID.MatchString(id) {
				if requested, ok := mintedAt(id); ok {
					requests++
					apart = max(apart, created.Sub(requested).Abs())
				} else {
					madeUpRequest = id
				}
			}
		}
		for _, block := range x.reply.blocks("thinking") {
			text, _ := block["signature"].(string)
			signature := decodeSignature(text)
			if signature.SignedAt == 0 {
				continue
			}
			signed := time.Unix(signature.SignedAt, 0)
			offset := outsideOf(signed, x.sent, x.received())
			signatures.add(offset)
			clock.SignedAt = signed.UnixMilli()
			if offset.Abs() > clockSlack {
				clock.Status = StatusFail
			}
			if dated {
				early = max(early, created.Sub(signed))
			}
		}
		clocks = append(clocks, clock)
	}
	if native == 0 && messages.count == 0 && signatures.count == 0 {
		check.conclude(StatusSkip, "The replies hold no time that can be read")
		return
	}
	slices.SortStableFunc(clocks, func(a, b Clock) int { return cmp.Compare(min(b.SignedAt, 1), min(a.SignedAt, 1)) })
	check.metric("clocks", clocks[:min(len(clocks), maxClocks)])

	if native > 0 {
		check.expect("Message ids hold a time", madeUp == "", r.tolerance(), "msg_01 + UUIDv7", cmp.Or(madeUp, fmt.Sprintf("%d / %d", native, native)))
	}
	within := fmt.Sprintf("± %.0f s", clockSlack.Seconds())
	if messages.count > 0 {
		check.expect("Message ids made during their requests", messages.off == 0, messages.status(), within, messages.text())
	}
	// Message ids in time prove that the clocks agree, so a signature that is not
	// was made for another request.
	reused := signatures.off > 0 && messages.count > 0 && messages.off == 0
	if signatures.count > 0 {
		status := signatures.status()
		if reused {
			status = StatusFail
		}
		check.expect("f21: signed during the request", signatures.off == 0, status, within, signatures.text())
		if messages.count > 0 && !reused {
			check.expect("f21: signed after the message id was made", early <= signedEarly, r.tolerance(), fmt.Sprintf("≥ −%.0f s", signedEarly.Seconds()), fmt.Sprintf("%+.1f s", -early.Seconds()))
		}
	}
	if requests > 0 || madeUpRequest != "" {
		check.expect("request-id made with the message id", madeUpRequest == "" && apart <= clockSlack, r.tolerance(), "≤ "+strings.TrimPrefix(within, "± "), cmp.Or(madeUpRequest, fmt.Sprintf("%.1f s", apart.Seconds())))
	}
	check.judge()

	params := map[string]any{"messages": messages.count, "signatures": signatures.count, "total": native, "count": strayed, "id": truncate(madeUp)}
	switch {
	case messages.off > 0:
		params["count"], params["total"], params["seconds"] = messages.off, messages.count, int(messages.worst.Abs().Seconds())
		check.conclude(check.Status, "{{count}} of {{total}} message ids were not made during their requests: up to {{seconds}} seconds off", params)
	case signatures.off > 0:
		params["count"], params["total"], params["seconds"] = signatures.off, signatures.count, int(signatures.worst.Abs().Seconds())
		check.conclude(check.Status, "{{count}} of {{total}} signatures were not made during their requests: up to {{seconds}} seconds off", params)
	case strayed > 0:
		check.relayed = true
		check.conclude(r.tolerance(), "{{count}} of {{total}} message ids look native but hold no time, so a relay made them up: {{id}}", params)
	case check.Status == StatusPass && signatures.count > 0:
		check.conclude(StatusPass, "The times in {{messages}} message ids and {{signatures}} signatures match their requests", params)
	case check.Status == StatusPass:
		check.conclude(StatusPass, "The times in {{messages}} message ids match their requests. The signatures hold no readable time", params)
	default:
		// What is left are ids that a relay wrote anew.
		check.relayed = true
	}
	// An honest relay does not hand out what was made for another request.
	if reused || messages.off > 0 && messages.status() == StatusFail || signatures.off > 0 && signatures.status() == StatusFail {
		check.scoreCap = redLine
	}
}
