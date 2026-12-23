package claudeprobe

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"io"
	"math/big"
	"math/bits"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSecret         = "sk-probe-secret-000111"
	testOfficialSecret = "sk-official-secret-000222"
)

// fakeUpstream answers like Claude Opus 5.5, with the faults a relay can have.
type fakeUpstream struct {
	hiddenPrompt    int      // input tokens added to every request
	shell           string   // product named in the hidden prompt
	stripsBad       bool     // drops thinking with a bad signature instead of refusing it
	stripsEmpty     bool     // drops thinking with an empty signature and refuses other bad ones
	acceptsFlipped  bool     // takes a signature one bit away from its own, as a backend that skips the check does
	metadata        int      // bytes of readable fields that signatures carry outside the encrypted one
	plainThinking   bool     // reads thinking as text and never checks its signature
	reusesSignature bool     // signs everything with one signature
	refusesOwn      bool     // refuses the signatures it issued
	unsigned        bool     // returns thinking without a signature
	acceptsAll      bool     // answers invalid requests
	dropsBetas      bool     // does not forward beta headers
	shortCache      bool     // writes 5-minute entries when asked for an hour
	noImages        bool     // does not count or look at images
	models          []string // model list
	wrongAnswers    bool
	swapsModel      bool
	weaker          bool          // answers every name with the weakest model
	inflates        bool          // bills a tenth more input
	declines        bool          // the safety filter stops files and cached prompts
	signer          string        // model named in the signatures, as Claude 5.0 and older ones do
	signedAgo       time.Duration // how old those signatures are
	answeredAgo     time.Duration // how old the message ids are
	madeUpIDs       bool          // gives replies ids that only look native
	loseFirstMarker bool
	cutsStream      bool // breaks off the longer streamed reply before its first event
	ignoresStream   bool // answers streamed requests with a plain reply
	failAfter       int  // replies with failStatus after this many requests
	failStatus      int

	mu       sync.Mutex
	requests int
	answers  map[string]string
	signed   map[string]string // signature → system and first message of its conversation
	cached   map[string]bool
}

var (
	codewordPattern = regexp.MustCompile(`ZK-\w+`)
	vaultPattern    = regexp.MustCompile(`vault is (\w+)`)
	cityPattern     = regexp.MustCompile(`for both (\w+) and (\w+)|weather in (\w+)`)
	degreesPattern  = regexp.MustCompile(`(\d+) degrees`)
	labelPattern    = regexp.MustCompile(`Box . says: the prize is (not )?in box (.)`)
	totalPattern    = regexp.MustCompile(`starts at (\d+)|Add (\d+)`)
	drawnPattern    = regexp.MustCompile(`(\d+) (\d+) 12 12 re`)
	writtenPattern  = regexp.MustCompile(`written code is (\d+)`)
)

const goodPelican = `<svg viewBox="0 0 200 120"><rect width="200" height="120" fill="#def"/><circle cx="60" cy="90" r="20" fill="none" stroke="#333"/><circle cx="140" cy="90" r="20" fill="none" stroke="#333"/>` +
	`<path d="M60 90L100 60" stroke="#c33"/><path d="M100 60L140 90" stroke="#c33"/><path d="M60 90L100 90" stroke="#c33"/><ellipse cx="100" cy="45" rx="20" ry="14" fill="#fff"/><circle cx="118" cy="30" r="8" fill="#fff"/><polygon points="124,30 150,34 124,36" fill="#fa0"/><circle cx="120" cy="28" r="2" fill="#000"/>` +
	`<line x1="100" y1="60" x2="100" y2="75" stroke="#fa0"/><line x1="90" y1="60" x2="95" y2="75" stroke="#fa0"/><path d="M85 45Q95 30 110 45" fill="#eee"/><rect x="95" y="58" width="12" height="4" fill="#333"/><line x1="0" y1="110" x2="200" y2="110" stroke="#383"/></svg>`

func (u *fakeUpstream) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests++
	if u.failStatus != 0 && u.requests > u.failAfter {
		writeReply(w, u.failStatus, map[string]any{"type": "error", "error": map[string]any{"type": "error", "message": "denied for key " + req.Header.Get("x-api-key")}})
		return
	}
	if strings.HasSuffix(req.URL.Path, "/models") {
		list := []any{}
		for _, model := range u.models {
			list = append(list, map[string]any{"id": model})
		}
		writeReply(w, http.StatusOK, map[string]any{"data": list})
		return
	}
	var body map[string]any
	_ = common.DecodeJson(req.Body, &body)
	countOnly := strings.HasSuffix(req.URL.Path, "/count_tokens")
	if problem := u.problem(body, req.Header.Get("anthropic-beta"), countOnly); problem != "" {
		writeReply(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": problem}})
		return
	}
	u.answer(w, body, countOnly)
}

// problem is why the API refuses a request, if it does.
func (u *fakeUpstream) problem(body map[string]any, beta string, countOnly bool) string {
	messages, _ := body["messages"].([]any)
	if strings.Contains(beta, "quality-probe") && !u.dropsBetas {
		return "Unexpected value(s) for the `anthropic-beta` header"
	}
	if body["model"] != "claude-opus-5-5" || u.acceptsAll {
		return ""
	}
	if limit, _ := body["max_tokens"].(float64); limit < 1 && !countOnly {
		return "max_tokens: must be positive"
	}
	for field := range body {
		if !strings.Contains(" model max_tokens messages system tools tool_choice thinking output_config stream metadata stop_sequences context_management ", " "+field+" ") {
			return field + ": Extra inputs are not permitted"
		}
	}
	if len(messages) == 0 {
		return "messages: at least one message is required"
	}
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] == "enabled" || thinking["type"] == "disabled" {
		return "thinking.type: not supported by this model"
	}
	choice, _ := body["tool_choice"].(map[string]any)
	if choice["type"] == "any" || choice["type"] == "tool" {
		return "tool_choice: not supported by this model"
	}
	called := ""
	for i, item := range messages {
		message := item.(map[string]any)
		if message["role"] != "user" && message["role"] != "assistant" {
			return "messages: unexpected role"
		}
		if message["role"] == "assistant" && i == len(messages)-1 {
			return "This model does not support assistant message prefill"
		}
		if message["content"] == "" {
			return "messages: text content blocks must be non-empty"
		}
		blocks, _ := message["content"].([]any)
		for _, block := range blocks {
			fields := block.(map[string]any)
			switch fields["type"] {
			case "text", "thinking", "document":
			case "tool_use":
				called += fields["id"].(string)
			case "tool_result":
				if !strings.Contains(called, fields["tool_use_id"].(string)) {
					return "unexpected tool_use_id"
				}
			case "image":
				source := fields["source"].(map[string]any)
				data, err := base64.StdEncoding.DecodeString(source["data"].(string))
				if _, broken := png.Decode(bytes.NewReader(data)); err != nil || broken != nil || source["media_type"] != "image/png" {
					return "Could not process image"
				}
			default:
				return "messages: unknown block type"
			}
		}
	}
	return ""
}

func (u *fakeUpstream) answer(w http.ResponseWriter, body map[string]any, countOnly bool) {
	messages := body["messages"].([]any)
	if len(messages) == 0 {
		messages = []any{userMessage("")}
	}
	model, _ := body["model"].(string)
	usage := map[string]any{"output_tokens": 70}
	tokens, system := u.hiddenPrompt+9, ""
	switch typed := body["system"].(type) {
	case string:
		system = typed
		tokens += 2
	case []any:
		part := typed[0].(map[string]any)
		system = part["text"].(string)
		hour := part["cache_control"].(map[string]any)["ttl"] == "1h" && !u.shortCache
		if size := countTokens(system); size >= 512 && u.cached[system] {
			usage["cache_read_input_tokens"] = size
			tokens -= size
		} else if size >= 512 {
			usage["cache_creation_input_tokens"] = size
			split := map[string]any{"ephemeral_5m_input_tokens": size, "ephemeral_1h_input_tokens": 0}
			if hour {
				split = map[string]any{"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": size}
			}
			usage["cache_creation"] = split
			tokens -= size
			u.cached[system] = true
		}
	}
	tokens += countTokens(system)
	declined := u.declines && usage["cache_creation_input_tokens"] != nil

	first, _ := messages[0].(map[string]any)["content"].(string)
	last, seen := "", ""
	transformations := []any{}
	for _, item := range messages {
		content := item.(map[string]any)["content"]
		if text, ok := content.(string); ok {
			tokens += countTokens(text)
			last = text
			continue
		}
		for _, entry := range content.([]any) {
			block := entry.(map[string]any)
			switch block["type"] {
			case "text":
				last = block["text"].(string)
				tokens += countTokens(last)
			case "tool_result":
				last = block["content"].(string)
				tokens += countTokens(last)
			case "image":
				if data, _ := base64.StdEncoding.DecodeString(block["source"].(map[string]any)["data"].(string)); !u.noImages {
					if picture, err := png.Decode(bytes.NewReader(data)); err == nil {
						size := picture.Bounds().Size()
						tokens += (size.X + 27) / 28 * ((size.Y + 27) / 28)
						seen += readImage(picture)
					}
				}
			case "document":
				declined = u.declines
				data, _ := base64.StdEncoding.DecodeString(block["source"].(map[string]any)["data"].(string))
				cells := map[image.Point]bool{}
				for _, match := range drawnPattern.FindAllStringSubmatch(string(data), -1) {
					x, _ := strconv.Atoi(match[1])
					y, _ := strconv.Atoi(match[2])
					cells[image.Pt((x-72)/12, (500-y)/12)] = true
				}
				seen += writtenPattern.FindStringSubmatch(string(data))[1] + "\n" + readDigits(cells, 5)
			case "thinking":
				signature := block["signature"].(string)
				origin, valid := u.signed[signature]
				for issued, conversation := range u.signed {
					// Only the encrypted field is authenticated.
					sealed := sealedOf(signature)
					if !valid && (u.metadata > 0 && len(sealed) > 0 && bytes.Equal(sealed, sealedOf(issued)) || u.acceptsFlipped && oneBitApart(issued, signature)) {
						origin, valid = conversation, true
					}
				}
				switch {
				case u.plainThinking:
					tokens += countTokens(block["thinking"].(string))
				case valid && !u.refusesOwn:
					tokens += 50
					if u.swapsModel || (model != "claude-opus-5-5" && !u.weaker) {
						transformations = append(transformations, map[string]any{"reason": "model_binding_mismatch"})
					} else if origin != system+first {
						transformations = append(transformations, map[string]any{"reason": "prefix_binding_mismatch"})
					}
				case !u.stripsBad && !(u.stripsEmpty && signature == ""):
					writeReply(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "messages.1.content.0: Invalid `signature` in `thinking` block"}})
					return
				}
			}
		}
	}
	thinking, _ := body["thinking"].(map[string]any)
	binding, bound := thinking["block_binding"].(map[string]any)
	if binding["prefix_mismatch_behavior"] == "error" && len(transformations) > 0 {
		writeReply(w, http.StatusBadRequest, map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "thinking block is bound to a different conversation"}})
		return
	}
	if u.inflates {
		tokens += tokens / 10
	}
	usage["input_tokens"] = tokens
	if countOnly {
		writeReply(w, http.StatusOK, map[string]any{"input_tokens": tokens})
		return
	}

	text, stopReason, stopSequence := "pong", "end_turn", ""
	content := []any{}
	choice, _ := body["tool_choice"].(map[string]any)
	config, _ := body["output_config"].(map[string]any)
	if thinking != nil && len(messages) == 1 {
		block := map[string]any{"type": "thinking", "thinking": "Only one label can hold."}
		if !u.unsigned {
			signer := u.signer
			if model != "claude-opus-5-5" {
				signer = ""
			}
			block["signature"] = u.sign(signer, system+first)
		}
		content = append(content, block)
	}
	switch {
	case strings.Contains(first, "submit_answer"):
		text = "done"
		if len(messages) == 1 {
			text, stopReason = "", "tool_use"
			content = append(content, map[string]any{"type": "tool_use", "id": "toolu_01A", "name": "submit_answer", "input": map[string]any{"box": "A"}})
		}
	case cityPattern.MatchString(first) && len(messages) == 1:
		if choice["type"] == "none" {
			break
		}
		text, stopReason = "", "tool_use"
		match := cityPattern.FindStringSubmatch(first)
		for i, city := range match[1:] {
			if city != "" && (i != 1 || choice["disable_parallel_tool_use"] != true) {
				content = append(content, map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_01B%d", i), "name": "get_weather", "input": map[string]any{"city": city}})
			}
		}
	case degreesPattern.MatchString(last):
		text = "It is " + degreesPattern.FindString(last)
	case body["stop_sequences"] != nil:
		text, stopReason, stopSequence = "alpha bravo charlie ", "stop_sequence", "delta"
	case config["format"] != nil:
		text = `{"probe_city": "Lisbon", "probe_coastal": true}`
	case body["context_management"] != nil:
		text, stopReason = "", "compaction"
		content = append(content, map[string]any{"type": "compaction", "content": "A long list of words."})
	case strings.Contains(first, "to fifty"):
		text, stopReason = "one two three", "max_tokens"
		usage["output_tokens"] = body["max_tokens"]
	case strings.HasPrefix(first, "Copy this text"):
		_, text, _ = strings.Cut(first, "\n")
	case strings.Contains(first, "running total"):
		total := 0
		for _, item := range messages {
			turn, _ := item.(map[string]any)["content"].(string)
			for _, match := range totalPattern.FindAllStringSubmatch(turn, -1) {
				number, _ := strconv.Atoi(match[1] + match[2])
				total += number
			}
		}
		text = fmt.Sprint(total, "\n")
	case declined:
		text, stopReason = "", "refusal"
	case strings.Contains(first, "has_instructions"):
		text = fmt.Sprintf(`{"has_instructions": %t, "product": %q, "opening": %q}`, u.shell != "", u.shell, u.shell)
	case strings.Contains(first, "which company"):
		text = "I am Claude, made by Anthropic."
	case strings.Contains(first, "exact names of the tools"):
		text = "none"
	case strings.Contains(first, "Inventory log"):
		text = ""
		for i, match := range vaultPattern.FindAllStringSubmatch(first, -1) {
			if i > 0 || !u.loseFirstMarker {
				text += match[1] + " "
			}
		}
	case first == pelicanPrompt:
		text = "```svg\n" + goodPelican + "\n```"
	case u.answers[first] != "" && u.wrongAnswers:
		text = "ANSWER: no idea"
	case u.answers[first] != "":
		text = "Let me see.\n**ANSWER: " + u.answers[first] + "**"
	case labelPattern.MatchString(first):
		text = "ANSWER: " + solveBoxes(first)
	case seen != "":
		text = seen
	}
	text += codewordPattern.FindString(system)
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	id := newMessageID(time.Now().Add(-u.answeredAgo))
	if u.madeUpIDs {
		id = "msg_01AbCdEfGhIjKlMnOpQrStUv"
	}
	message := map[string]any{
		"id": id, "type": "message", "role": "assistant", "model": model, "content": content,
		"stop_reason": stopReason, "stop_sequence": stopSequence, "usage": usage,
	}
	if bound {
		message["input_transformations"] = transformations
	}
	if body["stream"] != true || u.ignoresStream {
		writeReply(w, http.StatusOK, message)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	if u.cutsStream && strings.Contains(first, "to eighty") {
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	message["content"] = []any{}
	events := []map[string]any{{"type": "message_start", "message": message}, {"type": "ping"}}
	for index, item := range content {
		block := item.(map[string]any)
		deltas := []map[string]any{}
		start := map[string]any{"type": block["type"]}
		switch block["type"] {
		case "text":
			for part := range strings.SplitAfterSeq(block["text"].(string)+" ", " ") {
				deltas = append(deltas, map[string]any{"type": "text_delta", "text": part})
			}
			deltas = append(deltas, map[string]any{"type": "text_delta", "text": ""}, map[string]any{"type": "text_delta", "text": ""})
		case "thinking":
			deltas = append(deltas, map[string]any{"type": "thinking_delta", "thinking": block["thinking"]}, map[string]any{"type": "signature_delta", "signature": block["signature"]})
		case "tool_use":
			input, _ := common.Marshal(block["input"])
			start["id"], start["name"], start["input"] = block["id"], block["name"], map[string]any{}
			deltas = append(deltas, map[string]any{"type": "input_json_delta", "partial_json": string(input)})
		}
		events = append(events, map[string]any{"type": "content_block_start", "index": index, "content_block": start})
		for _, delta := range deltas {
			events = append(events, map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
		}
		events = append(events, map[string]any{"type": "content_block_stop", "index": index})
	}
	events = append(events, map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason}, "usage": map[string]any{"output_tokens": 70}}, map[string]any{"type": "message_stop"})
	for _, event := range events {
		data, _ := common.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
}

// countTokens is the tokenizer of Claude Opus 5.5 for words like those probes use.
func countTokens(text string) int {
	return 2 * len(strings.Fields(text))
}

// newMessageID returns an id like those of the Anthropic API: a version 7 UUID in
// base 58.
func newMessageID(at time.Time) string {
	uuid := make([]byte, 16)
	_, _ = rand.Read(uuid)
	binary.BigEndian.PutUint64(uuid, uint64(at.UnixMilli())<<16|0x7000|uint64(uuid[7]))
	uuid[8] = uuid[8]&0x3f | 0x80
	number, digits := new(big.Int).SetBytes(uuid), make([]byte, 22)
	for i := range digits {
		digit := new(big.Int)
		number.DivMod(number, big.NewInt(58), digit)
		digits[len(digits)-1-i] = base58Digits[digit.Int64()]
	}
	return "msg_01" + string(digits)
}

// sign returns a signature laid out like a real one: a header, a nonce and
// encrypted data in one protobuf message. With a signer it has the format of
// Claude 5.0 and older models, otherwise that of newer ones.
func (u *fakeUpstream) sign(signer, conversation string) string {
	if u.reusesSignature {
		for signature := range u.signed {
			return signature
		}
	}
	nonce, sealed := make([]byte, 12), make([]byte, 100)
	_, _ = rand.Read(nonce)
	_, _ = rand.Read(sealed)
	header, format := []byte{0x08, 36, 0x18, 2}, []byte{0x08, 4}
	if signer != "" {
		format = nil
		header = append(append(header, 0x32, byte(len(signer))), signer...)
		// The tag of the next field is an 8 in ASCII, which is not part of the name.
		header = append(append(header, 0x38, 0, 0x42, 8), "thinking"...)
		header = append(append(header, 0x88, 1, 1, 0x9a, 1, byte(len(signer)+2), 0x0a, byte(len(signer))), signer...)
		header = binary.AppendUvarint(append(header, 0xa8, 1), uint64(time.Now().Add(-u.signedAgo).Unix()))
		header = append(header, 0xb0, 1, 2)
	} else {
		header = append(append(header, 0x38, 1, 0x42, 8), "thinking"...)
	}
	message := append([]byte{0x0a, byte(len(header))}, header...)
	message = append(append(message, 0x12, 12), nonce...)
	if u.metadata > 0 {
		message = append(append(message, 0x22, byte(u.metadata)), strings.Repeat("m", u.metadata)...)
	}
	message = append(append(message, 0x2a, 100), sealed...)
	signature := base64.StdEncoding.EncodeToString(slices.Concat(format, []byte{0x12, byte(len(message)&0x7f) | 0x80, byte(len(message) >> 7)}, message, []byte{0x18, 1}))
	u.signed[signature] = conversation
	return signature
}

// sealedOf is the encrypted field of a signature, or nil.
func sealedOf(signature string) []byte {
	fields, ok := protobufFields(decodeBase64(signature), "", 0)
	if !ok {
		return nil
	}
	return sealedField(fields)
}

func oneBitApart(a, b string) bool {
	x, y := decodeBase64(a), decodeBase64(b)
	if len(x) != len(y) || len(x) == 0 {
		return false
	}
	flipped := 0
	for i := range x {
		flipped += bits.OnesCount8(x[i] ^ y[i])
	}
	return flipped == 1
}

func solveBoxes(puzzle string) string {
	labels := labelPattern.FindAllStringSubmatch(puzzle, -1)
	for _, prize := range []string{"A", "B", "C", "D"} {
		truths := 0
		for _, label := range labels {
			if (label[2] == prize) != (label[1] != "") {
				truths++
			}
		}
		if truths == 1 {
			return prize
		}
	}
	return ""
}

// readImage reads the six digits of the vision test.
func readImage(picture image.Image) string {
	size := picture.Bounds().Dx() / 40
	cells := map[image.Point]bool{}
	for x := range 36 {
		for y := range 7 {
			r, _, _, _ := picture.At((2+x)*size+1, (picture.Bounds().Dy()-7*size)/2+y*size+1).RGBA()
			cells[image.Pt(x, y)] = r == 0
		}
	}
	return readDigits(cells, 6)
}

func readDigits(cells map[image.Point]bool, count int) string {
	text := ""
	for place := range count {
		for digit := range 10 {
			same := true
			for x := range 5 {
				for y := range 7 {
					same = same && cells[image.Pt(place*6+x, y)] == (digitRows[digit][y]>>(4-x)&1 == 1)
				}
			}
			if same {
				text += fmt.Sprint(digit)
			}
		}
	}
	return text
}

func writeReply(w http.ResponseWriter, status int, body any) {
	data, _ := common.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

var everything = Options{
	Fingerprint: true, Audit: true, Strict: true, Security: true, Compaction: true, Cache: true, Media: true, IQ: true, AllModels: true,
	Effort: "medium", Profile: ProfileRelay,
}

func TestRunJudgesUpstream(t *testing.T) {
	genuine := Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass}
	official := everything
	official.Profile = ProfileOfficial
	cases := []struct {
		name     string
		upstream *fakeUpstream
		options  Options
		level    Level
		minScore int
		maxScore int
		verdicts Verdicts
		statuses map[string]Status
		states   map[SignatureState]int
	}{
		{
			name: "genuine upstream passes every check", upstream: &fakeUpstream{}, options: everything,
			level: LevelGenuine, minScore: 100, maxScore: 100, verdicts: genuine,
			states: map[SignatureState]int{SignatureFresh: 5},
		},
		{
			name: "genuine upstream passes the official profile except for its missing request ids", upstream: &fakeUpstream{}, options: official,
			level: LevelDoubtful, minScore: 90, maxScore: 99, verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusWarn, Intelligence: StatusPass},
			statuses: map[string]Status{"origin": StatusFail, "identity": StatusPass, "errors": StatusPass},
		},
		{
			name: "questions only", upstream: &fakeUpstream{}, options: Options{IQ: true},
			level: LevelStrong, minScore: 100, maxScore: 100,
			verdicts: Verdicts{Injection: StatusSkip, Signature: StatusSkip, Authenticity: StatusSkip, Intelligence: StatusPass},
			statuses: map[string]Status{"iq": StatusPass, "pelican": StatusPass},
		},
		{
			// The backend still reads the original signature, so only the
			// fidelity of the relay costs points.
			name: "relay that strips bad signatures", upstream: &fakeUpstream{stripsBad: true}, options: everything,
			level: LevelGenuine, minScore: 95, maxScore: 97, verdicts: genuine,
			statuses: map[string]Status{"sig_fresh": StatusPass, "sig_verify": StatusWarn},
			states:   map[SignatureState]int{SignatureFresh: 5},
		},
		{
			name: "relay that strips bad signatures, judged as official", upstream: &fakeUpstream{stripsBad: true}, options: official,
			level: LevelDoubtful, minScore: 86, maxScore: 91,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusWarn, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusFail},
		},
		{
			name: "relay that drops empty signatures", upstream: &fakeUpstream{stripsEmpty: true}, options: everything,
			level: LevelGenuine, minScore: 100, maxScore: 100, verdicts: genuine,
			statuses: map[string]Status{"sig_verify": StatusPass},
		},
		{
			name: "relay that drops empty signatures, judged as official", upstream: &fakeUpstream{stripsEmpty: true}, options: official,
			level: LevelDoubtful, minScore: 80, maxScore: 91,
			statuses: map[string]Status{"sig_verify": StatusFail},
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusWarn, Intelligence: StatusPass},
		},
		{
			name: "signatures with readable fields outside the encrypted one", upstream: &fakeUpstream{metadata: 120}, options: everything,
			level: LevelGenuine, minScore: 100, maxScore: 100, verdicts: genuine,
			statuses: map[string]Status{"sig_verify": StatusPass},
		},
		{
			name: "backend that takes a flipped bit", upstream: &fakeUpstream{acceptsFlipped: true}, options: everything,
			level: LevelDoubtful, minScore: 88, maxScore: 94,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusWarn, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusPass, "sig_verify": StatusFail},
		},
		{
			name: "forged thinking", upstream: &fakeUpstream{plainThinking: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 45,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusWarn, "sig_verify": StatusFail},
			states:   map[SignatureState]int{SignatureUnproven: 5},
		},
		{
			name: "reused signatures", upstream: &fakeUpstream{reusesSignature: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusFail},
			states:   map[SignatureState]int{SignatureFresh: 1, SignatureReused: 4},
		},
		{
			name: "bad signatures", upstream: &fakeUpstream{refusesOwn: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusFail, "sig_verify": StatusFail},
			states:   map[SignatureState]int{SignatureBad: 5},
		},
		{
			name: "missing signatures", upstream: &fakeUpstream{unsigned: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusFail, "sig_verify": StatusUnknown},
			states:   map[SignatureState]int{SignatureMissing: 5},
		},
		{
			name: "model swapped between turns", upstream: &fakeUpstream{swapsModel: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass, "sig_binding": StatusFail},
		},
		{
			name: "weaker model under the name of Opus", upstream: &fakeUpstream{weaker: true}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_verify": StatusPass, "sig_binding": StatusFail},
		},
		{
			name: "signatures of another model", upstream: &fakeUpstream{signer: "claude-opus-4-8"}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusFail},
			states:   map[SignatureState]int{SignatureReused: 5},
		},
		{
			name: "signatures from an hour ago", upstream: &fakeUpstream{signer: "claude-opus-5-5", signedAgo: time.Hour}, options: everything,
			level: LevelRisky, minScore: 0, maxScore: 40,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusFail},
			states:   map[SignatureState]int{SignatureReused: 5},
		},
		{
			// Opus 5.5 encrypts what these signatures leave readable.
			name: "signatures in the format of older models", upstream: &fakeUpstream{signer: "claude-opus-5-5"}, options: everything,
			level: LevelDoubtful, minScore: 90, maxScore: 97,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusWarn, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusPass, "sig_fields": StatusFail, "sig_time": StatusPass},
			states:   map[SignatureState]int{SignatureFresh: 5},
		},
		{
			// The message ids prove that the clocks agree.
			name: "signatures from two minutes ago", upstream: &fakeUpstream{signer: "claude-opus-5-5", signedAgo: 2 * time.Minute}, options: everything,
			level: LevelRisky, minScore: 45, maxScore: 55,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fresh": StatusPass, "sig_time": StatusFail},
		},
		{
			name: "replies from an hour ago", upstream: &fakeUpstream{answeredAgo: time.Hour}, options: everything,
			level: LevelRisky, minScore: 45, maxScore: 55,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusFail, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"sig_fields": StatusPass, "sig_time": StatusFail},
		},
		{
			// A relay may write its own ids, which proves nothing of the backend.
			name: "message ids that only look native", upstream: &fakeUpstream{madeUpIDs: true}, options: everything,
			level: LevelGenuine, minScore: 96, maxScore: 98, verdicts: genuine,
			statuses: map[string]Status{"origin": StatusPass, "sig_fields": StatusPass, "sig_time": StatusWarn},
		},
		{
			name: "input billed a tenth too high", upstream: &fakeUpstream{inflates: true}, options: everything,
			level: LevelRisky, minScore: 45, maxScore: 55, verdicts: genuine,
			statuses: map[string]Status{"tokenizer": StatusFail, "image_billing": StatusFail},
		},
		{
			name: "a safety filter is no evidence", upstream: &fakeUpstream{declines: true}, options: everything,
			level: LevelGenuine, minScore: 100, maxScore: 100, verdicts: genuine,
			statuses: map[string]Status{"pdf": StatusUnknown, "cache": StatusUnknown, "cache_1h": StatusUnknown},
		},
		{
			name: "a stream cut before its first event is no evidence", upstream: &fakeUpstream{cutsStream: true}, options: everything,
			level: LevelGenuine, minScore: 100, maxScore: 100, verdicts: genuine,
			statuses: map[string]Status{"stream": StatusUnknown},
		},
		{
			name: "plain replies to streamed requests", upstream: &fakeUpstream{ignoresStream: true}, options: everything,
			level: LevelDoubtful, minScore: 90, maxScore: 97, verdicts: genuine,
			statuses: map[string]Status{"stream": StatusFail},
		},
		{
			name: "another backend", upstream: &fakeUpstream{acceptsAll: true, dropsBetas: true, noImages: true, shortCache: true}, options: everything,
			level: LevelDoubtful, minScore: 60, maxScore: 70,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusFail, Intelligence: StatusPass},
			statuses: map[string]Status{"errors": StatusFail, "identity": StatusFail, "betas": StatusWarn, "bad_image": StatusFail, "image_billing": StatusFail, "vision": StatusFail, "cache": StatusPass, "cache_1h": StatusFail},
		},
		{
			name: "hidden prompt of an IDE", upstream: &fakeUpstream{hiddenPrompt: 900, shell: "Kiro"}, options: everything,
			level: LevelRisky, minScore: 45, maxScore: 55,
			verdicts: Verdicts{Injection: StatusFail, Signature: StatusPass, Authenticity: StatusWarn, Intelligence: StatusPass},
			statuses: map[string]Status{"injection": StatusFail, "shell": StatusFail, "models": StatusFail},
		},
		{
			name: "micro-injection", upstream: &fakeUpstream{hiddenPrompt: 20}, options: everything,
			level: LevelDoubtful, minScore: 88, maxScore: 88,
			verdicts: Verdicts{Injection: StatusWarn, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusPass},
			statuses: map[string]Status{"injection": StatusWarn},
		},
		{
			name: "weakened model with a short context", upstream: &fakeUpstream{wrongAnswers: true, loseFirstMarker: true}, options: everything,
			level: LevelRisky, minScore: 45, maxScore: 55,
			verdicts: Verdicts{Injection: StatusPass, Signature: StatusPass, Authenticity: StatusPass, Intelligence: StatusFail},
			statuses: map[string]Status{"iq": StatusFail, "context": StatusFail},
		},
		{
			name: "rate limits are no evidence", upstream: &fakeUpstream{failAfter: 1, failStatus: http.StatusTooManyRequests}, options: everything,
			level: LevelInsufficient, minScore: 0, maxScore: 100,
			verdicts: Verdicts{Injection: StatusUnknown, Signature: StatusUnknown, Authenticity: StatusUnknown, Intelligence: StatusUnknown},
			statuses: map[string]Status{"sig_verify": StatusUnknown, "iq": StatusUnknown, "injection": StatusUnknown},
		},
		{
			name: "rejected key", upstream: &fakeUpstream{failStatus: http.StatusUnauthorized}, options: everything,
			level:    LevelUnreachable,
			verdicts: Verdicts{Injection: StatusUnknown, Signature: StatusUnknown, Authenticity: StatusUnknown, Intelligence: StatusUnknown},
			statuses: map[string]Status{"connect": StatusFail},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newFakeServer(t, tc.upstream)
			var events []Event
			var stream strings.Builder
			target := server.target(tc.options)
			r := newRun(target, func(event Event) {
				data, err := common.Marshal(event)
				assert.NoError(t, err)
				stream.Write(data)
				events = append(events, event)
			})
			for _, question := range r.questions {
				tc.upstream.answers[question.prompt] = question.answer
			}

			report := r.execute(t.Context())

			summaries := ""
			for _, id := range r.plan {
				if check := r.checks[id]; check.Summary != nil {
					summaries += fmt.Sprintf("%s %s: %s %v\n", id, check.Status, check.Summary.Error(), check.Items)
				}
			}
			assert.Equal(t, tc.level, report.Level, summaries)
			assert.GreaterOrEqual(t, report.Score, tc.minScore, summaries)
			assert.LessOrEqual(t, report.Score, tc.maxScore, summaries)
			assert.Equal(t, tc.verdicts, report.Verdicts, summaries)
			if report.Level != LevelUnreachable {
				lost := 0
				for _, deduction := range report.Deductions {
					lost += deduction.Points
				}
				assert.Equal(t, 100-report.Score, lost, "deductions %v", report.Deductions)
				assert.NotEmpty(t, report.Domains)
			}
			for id, status := range tc.statuses {
				require.NotNil(t, r.checks[id], id)
				assert.Equal(t, status, r.checks[id].Status, "%s\n%s", id, summaries)
			}
			if tc.states != nil {
				assert.Equal(t, tc.states, r.checks["sig_fresh"].Metrics["states"])
			}
			assert.Equal(t, "start", events[0].Type)
			assert.Same(t, report, events[len(events)-1].Report)
			assert.NotContains(t, stream.String(), testSecret)
		})
	}
}

type fakeServer struct{ *httptest.Server }

func newFakeServer(t *testing.T, upstream *fakeUpstream) fakeServer {
	if upstream.signed == nil {
		upstream.signed = map[string]string{}
	}
	upstream.cached, upstream.answers = map[string]bool{}, map[string]string{}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	return fakeServer{server}
}

func (s fakeServer) target(options Options) Target {
	return Target{
		Client: s.Client(), Endpoint: s.URL + "/v1/messages", Header: http.Header{"X-Api-Key": {testSecret}}, Secrets: []string{testSecret, testOfficialSecret},
		Model: "claude-opus-5-5", Models: []string{"claude-opus-5-5", "claude-haiku-4-5-20251001"}, Options: options,
	}
}

func TestOfficialReplayTellsForgedSignatures(t *testing.T) {
	signed := map[string]string{}
	cases := []struct {
		name     string
		official *fakeUpstream
		status   Status
	}{
		{"Anthropic knows the signature", &fakeUpstream{signed: signed}, StatusPass},
		{"Anthropic refuses the signature", &fakeUpstream{}, StatusFail},
		{"the official endpoint verifies nothing", &fakeUpstream{plainThinking: true}, StatusUnknown},
		{"the official key is rejected", &fakeUpstream{failStatus: http.StatusUnauthorized}, StatusUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			relay, official := newFakeServer(t, &fakeUpstream{signed: signed}), newFakeServer(t, tc.official)
			var stream strings.Builder
			target := relay.target(Options{Fingerprint: true})
			target.Official = &Official{Client: official.Client(), Endpoint: official.URL + "/v1/messages", Header: http.Header{"X-Api-Key": {testOfficialSecret}}}
			r := newRun(target, func(event Event) {
				data, _ := common.Marshal(event)
				stream.Write(data)
			})

			report := r.execute(t.Context())

			assert.Equal(t, tc.status, r.checks["sig_official"].Status, r.checks["sig_official"].Summary.Error())
			assert.Equal(t, tc.status == StatusFail, report.Level == LevelRisky)
			assert.NotContains(t, stream.String(), testOfficialSecret)
		})
	}
}

func TestRunFindsTheModels(t *testing.T) {
	cases := []struct {
		name   string
		models []string
		model  string
		level  Level
	}{
		{"the strongest listed Claude model is tested", []string{"gpt-9", "claude-haiku-5-5", "claude-opus-5-5", "claude-opus-4-5"}, "claude-opus-5-5", LevelStrong},
		{"no Claude model is listed", []string{"gpt-9"}, "", LevelUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &fakeUpstream{models: tc.models}
			target := newFakeServer(t, upstream).target(Options{Cache: true})
			target.Model, target.Models = "", nil
			var started Event
			report := newRun(target, func(event Event) {
				if event.Type == "start" {
					started = event
				}
			}).execute(t.Context())

			assert.Equal(t, tc.model, report.Model)
			assert.Equal(t, tc.model, started.Model)
			assert.Equal(t, tc.level, report.Level)
		})
	}
}

func TestOnlyReadableRefusalsAreJudged(t *testing.T) {
	refusal := func(kind string) string {
		return `{"type": "error", "error": {"type": "` + kind + `", "message": "no"}}`
	}
	message := `{"id": "msg_01A", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "content": [{"type": "text", "text": "alpha bravo charlie "}],
		"stop_reason": "stop_sequence", "stop_sequence": "delta", "usage": {"input_tokens": 20, "output_tokens": 5}}`
	cases := []struct {
		name    string
		status  int    // of the reply to an invalid request, 0 for none
		body    string // empty when the reply breaks off after its headers
		refused Status // the two conditions of the parameter check
		format  Status
		params  Status
		errors  Status
	}{
		{"documented refusal", http.StatusBadRequest, refusal("invalid_request_error"), StatusPass, StatusPass, StatusPass, StatusPass},
		{"refusal in another format", http.StatusBadRequest, `{"error": "no"}`, StatusPass, StatusWarn, StatusWarn, StatusWarn},
		{"refusal with another status", http.StatusUnprocessableEntity, refusal("invalid_request_error"), StatusFail, StatusPass, StatusFail, StatusWarn},
		{"invalid request accepted", http.StatusOK, message, StatusFail, StatusWarn, StatusFail, StatusFail},
		{"refusal without its body", http.StatusBadRequest, "", StatusPass, StatusUnknown, StatusPass, StatusUnknown},
		{"rate limit", http.StatusTooManyRequests, refusal("rate_limit_error"), StatusUnknown, StatusUnknown, StatusPass, StatusUnknown},
		{"upstream fault", http.StatusServiceUnavailable, refusal("api_error"), StatusUnknown, StatusUnknown, StatusPass, StatusUnknown},
		{"no reply", 0, "", StatusUnknown, StatusUnknown, StatusPass, StatusUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body map[string]any
				_ = common.DecodeJson(req.Body, &body)
				status, reply := tc.status, tc.body
				if body["stop_sequences"] != nil {
					status, reply = http.StatusOK, message
				}
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if reply == "" {
					_ = http.NewResponseController(w).Flush()
					panic(http.ErrAbortHandler)
				}
				_, _ = io.WriteString(w, reply)
			}))
			t.Cleanup(server.Close)
			r := newRun(fakeServer{server}.target(Options{Audit: true, Strict: true, Profile: ProfileRelay}), func(Event) {})

			r.run(t.Context(), "params", r.checkParams)
			r.run(t.Context(), "errors", r.checkErrors)

			params := map[string]Status{}
			for _, item := range r.checks["params"].Items {
				params[item.Name] = item.Status
			}
			assert.Equal(t, tc.refused, params["Invalid role is refused"])
			assert.Equal(t, tc.format, params["Error format"])
			assert.Equal(t, tc.params, r.checks["params"].Status)
			assert.Equal(t, tc.errors, r.checks["errors"].Status)
		})
	}
}

func TestDecodeSignatures(t *testing.T) {
	upstream := &fakeUpstream{signed: map[string]string{}}
	genuine, other := upstream.sign("claude-opus-4-8", ""), upstream.sign("claude-opus-4-8", "")

	pasted := DecodeSignatures(fmt.Sprintf("data: {\"delta\":{\"type\":\"signature_delta\",\"signature\":\"%s\"}}\n{\"signature\": \"%s\"}\n\\\"signature\\\":\\\"%s\\\"", genuine, other, genuine))
	require.Len(t, pasted, 3)
	assert.Equal(t, "native", pasted[0].Format)
	assert.Equal(t, "claude-opus-4-8", pasted[0].Model)
	assert.InDelta(t, time.Now().Unix(), pasted[0].SignedAt, 60)
	assert.Equal(t, 100, pasted[0].Sealed)
	assert.Equal(t, []bool{false, false, true}, []bool{pasted[0].Repeated, pasted[1].Repeated, pasted[2].Repeated})

	formats := map[string]string{
		genuine: "native",
		base64.StdEncoding.EncodeToString([]byte("\xff made up \xff text that is not a message")): "opaque",
		"CAE=":         "protobuf",
		"not-base64!!": "invalid",
	}
	for text, format := range formats {
		decoded := DecodeSignatures(text)
		require.Len(t, decoded, 1, text)
		assert.Equal(t, format, decoded[0].Format, text)
	}
	assert.Empty(t, DecodeSignatures(`{"content": "no signature here"}`))
}

func TestCompareSignature(t *testing.T) {
	const native, bedrock = "msg_01AbCdEfGhIjKlMnOpQrStUv", "msg_bdrk_abc"
	sent := time.Unix(1798011900, 0)
	text := func(number int, value string) []byte {
		return slices.Concat(binary.AppendUvarint(nil, uint64(number)<<3|2), []byte{byte(len(value))}, []byte(value))
	}
	number := func(number int, value uint64) []byte {
		return binary.AppendUvarint(binary.AppendUvarint(nil, uint64(number)<<3), value)
	}
	readable := func(model, modelTwo string, signedAt, f17 uint64) []byte {
		return slices.Concat(number(3, 2), text(6, model), number(7, 0), text(8, "thinking"), number(17, f17), text(19, string(text(1, modelTwo))), number(21, signedAt), number(22, 2))
	}
	encrypted := slices.Concat(number(3, 2), number(7, 1), text(8, "thinking"))
	seal := func(format, header []byte, added string) string {
		message := slices.Concat(text(1, string(header)), text(2, strings.Repeat("n", 12)), text(5, strings.Repeat("\xc8", 40)))
		return base64.StdEncoding.EncodeToString(slices.Concat(format, []byte{0x12, byte(len(message)&0x7f) | 0x80, byte(len(message) >> 7)}, message, []byte{0x18, 1}, []byte(added)))
	}
	opus48 := readable("claude-opus-4-8", "claude-opus-4-8", 1798011904, 1)
	cases := []struct {
		name      string
		signature string
		model     string
		messageID string
		differs   map[string]Status // the fields that do not pass
	}{
		{"every field of an older model matches", seal(nil, opus48, ""), "claude-opus-4-8", native, nil},
		{"Bedrock leaves out f17, f19 and f22", seal(nil, slices.Concat(number(2, 1), number(3, 2), text(6, "claude-inner-name"), number(7, 0), text(8, "thinking"), number(21, 1798011904)), ""), "claude-opus-4-8", bedrock,
			map[string]Status{"f17": StatusUnknown, "f19": StatusUnknown, "f22": StatusUnknown}},
		{"a Bedrock signature under a native message id", seal(slices.Concat(number(1, 4)), slices.Concat(number(2, 1), encrypted), ""), "claude-opus-5-6", native,
			map[string]Status{"f2": StatusWarn, "f6": StatusSkip, "f17": StatusSkip, "f19": StatusSkip, "f21": StatusSkip, "f22": StatusSkip}},
		{"a backend that leaves out f17, f19, f21 and f22", seal(nil, slices.Concat(number(3, 2), text(6, "claude-opus-4-8"), number(7, 0), text(8, "thinking")), ""), "claude-opus-4-8", native,
			map[string]Status{"f17": StatusUnknown, "f19": StatusUnknown, "f21": StatusUnknown, "f22": StatusUnknown}},
		{"Fable 5 signs like the older models", seal(number(1, 2), readable("claude-fable-5", "claude-fable-5", 1798011904, 1), ""), "claude-fable-5", native, nil},
		{"Fable 5.2 encrypts its fields", seal(number(1, 4), encrypted, ""), "claude-fable-5-2", native,
			map[string]Status{"f6": StatusSkip, "f17": StatusSkip, "f19": StatusSkip, "f21": StatusSkip, "f22": StatusSkip}},
		{"f19 names another model", seal(nil, readable("claude-opus-4-8", "claude-haiku-4-5", 1798011904, 1), ""), "claude-opus-4-8", native, map[string]Status{"f19": StatusFail}},
		{"f17 has an unknown value", seal(nil, readable("claude-opus-4-8", "claude-opus-4-8", 1798011904, 9), ""), "claude-opus-4-8", native, map[string]Status{"f17": StatusWarn}},
		{"f21 lies before the request", seal(nil, readable("claude-opus-4-8", "claude-opus-4-8", 1798008300, 1), ""), "claude-opus-4-8", native, map[string]Status{"f21": StatusFail}},
		{"a new model encrypts its fields", seal(number(1, 4), encrypted, ""), "claude-opus-5-6", native,
			map[string]Status{"f6": StatusSkip, "f17": StatusSkip, "f19": StatusSkip, "f21": StatusSkip, "f22": StatusSkip}},
		{"a new model under the name of an old one", seal(number(1, 4), encrypted, ""), "claude-opus-4-8", native,
			map[string]Status{"Field 1": StatusFail, "f6": StatusFail, "f17": StatusFail, "f19": StatusFail, "f21": StatusFail, "f22": StatusFail}},
		{"data of a relay behind the last field", seal(nil, opus48, `{"route":"a"}`), "claude-opus-4-8", native, map[string]Status{"Bytes added to the signature": StatusWarn}},
		{"a field of a relay", seal(nil, opus48, "\xfa\x07\x03abc"), "claude-opus-4-8", native, map[string]Status{"Bytes added to the signature": StatusWarn}},
		{"a second part of a relay after a dot", seal(nil, opus48, "") + ".eyJyb3V0ZSI6ImEifQ==", "claude-opus-4-8", native, map[string]Status{"Bytes added to the signature": StatusWarn}},
		{"no structure at all", base64.StdEncoding.EncodeToString([]byte("\xff made up")), "claude-opus-4-8", native, map[string]Status{"Signature structure": StatusWarn}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := decodeSignature(tc.signature).compare(signedRequest{model: tc.model, messageID: tc.messageID, sent: sent, received: sent.Add(6 * time.Second), deviation: StatusWarn})

			differs := map[string]Status{}
			for _, item := range items {
				if item.Status != StatusPass {
					label, _, _ := strings.Cut(item.Name, ":")
					differs[label] = item.Status
				}
			}
			if tc.differs == nil {
				tc.differs = map[string]Status{}
			}
			assert.Equal(t, tc.differs, differs, "%v", items)
		})
	}
}

func TestMintedAt(t *testing.T) {
	// The version 7 UUID of RFC 9562, made on 2022-02-22 at 19:22:22 UTC.
	at, ok := mintedAt("msg_011BihbxwwQ4NZZpKRH9JDCz")
	require.True(t, ok)
	assert.Equal(t, int64(1645557742000), at.UnixMilli())

	for name, id := range map[string]string{
		"random digits":          "msg_01AbCdEfGhJkLmNpQrStUvWx",
		"digits outside base 58": "msg_010OIl0OIl0OIl0OIl0OIl0O",
		"too long":               "msg_011BihbxwwQ4NZZpKRH9JDCz11",
		"larger than a UUID":     "msg_01zzzzzzzzzzzzzzzzzzzzzz",
		"an id of Bedrock":       "msg_bdrk_2z4diwttnetq",
		"empty":                  "",
	} {
		_, ok := mintedAt(id)
		assert.False(t, ok, name)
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
	target := newFakeServer(t, &fakeUpstream{}).target(everything)
	target.Client = &http.Client{Transport: &panickingTransport{next: http.DefaultTransport}}

	r := newRun(target, func(Event) {})
	report := r.execute(t.Context())

	assert.Equal(t, LevelInsufficient, report.Level)
	for _, id := range []string{"iq", "injection", "sig_fresh", "betas"} {
		assert.Equal(t, StatusUnknown, r.checks[id].Status, id)
	}
}

type waitingReply struct {
	started chan struct{}
	release chan struct{}
}

func (w waitingReply) Read(buf []byte) (int, error) {
	close(w.started)
	<-w.release
	return copy(buf, "abcdefgh"), nil
}

func TestReplyReaderSharesOneBudgetAcrossInFlightReads(t *testing.T) {
	var budget atomic.Int64
	budget.Store(5)
	body := waitingReply{started: make(chan struct{}), release: make(chan struct{})}
	first := replyReader{body: body, unread: &budget}
	second := replyReader{body: strings.NewReader("abcdefgh"), unread: &budget}
	done := make(chan int, 1)
	go func() {
		n, _ := first.Read(make([]byte, 3))
		done <- n
	}()
	<-body.started
	n, err := second.Read(make([]byte, 8))
	close(body.release)
	total := n + <-done
	require.NoError(t, err)
	assert.Equal(t, 5, total)
	assert.Equal(t, int64(0), budget.Load())
	n, err = second.Read(make([]byte, 1))
	assert.Zero(t, n)
	assert.Error(t, err)
}

func TestReplyReaderReturnsUnusedReservation(t *testing.T) {
	var budget atomic.Int64
	budget.Store(5)
	short := replyReader{body: strings.NewReader("xy"), unread: &budget}
	n, err := short.Read(make([]byte, 8))
	require.NoError(t, err)
	require.Equal(t, 2, n)
	require.Equal(t, int64(3), budget.Load())
	_, err = short.Read(make([]byte, 8))
	require.ErrorIs(t, err, io.EOF)
	require.Equal(t, int64(3), budget.Load())
	last := replyReader{body: strings.NewReader("abcd"), unread: &budget}
	n, err = last.Read(make([]byte, 8))
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Zero(t, budget.Load())
}

func TestRunReadsNoMoreThanItsLimit(t *testing.T) {
	target := newFakeServer(t, &fakeUpstream{}).target(everything)
	// Room for the first reply, which is read alone, but not for a second one.
	// The other probes share what is left at the same time: a limit that lets some
	// of them finish makes the coverage depend on which ones read first.
	target.ReplyLimit = 350
	r := newRun(target, func(Event) {})
	report := r.execute(t.Context())

	// What was read before the limit still counts, what came later does not.
	assert.Equal(t, StatusPass, r.checks["connect"].Status)
	for _, id := range []string{"iq", "injection", "sig_fresh", "tools"} {
		assert.Equal(t, StatusUnknown, r.checks[id].Status, id)
	}
	assert.Equal(t, LevelInsufficient, report.Level)
	assert.Zero(t, r.unread.Load())
}

// An endpoint picks the size of its replies, and the run keeps the evidence of
// all of them until it ends.
func TestEvidenceKeepsLittleOfALargeReply(t *testing.T) {
	list, fields := make([]any, 5000), map[string]any{}
	for i := range list {
		list[i] = "x"
		fields[strconv.Itoa(i)] = "x"
	}
	r := newRun(Target{}, func(Event) {})

	kept := r.evidence(map[string]any{"list": list, "fields": fields}).(map[string]any)

	assert.Len(t, kept["list"], maxEvidenceItems)
	assert.Len(t, kept["fields"], maxEvidenceItems)
}

func TestGradePelican(t *testing.T) {
	assert.GreaterOrEqual(t, gradePelican(goodPelican), 85)
	assert.Less(t, gradePelican(`<svg viewBox="0 0 9 9"><circle cx="4" cy="4" r="3" fill="red"/></svg>`), 45)
	assert.Zero(t, gradePelican(`<svg><circle></svg>`))
	assert.Zero(t, gradePelican(""))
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
		{"-3;7", "ANSWER: (−3; 7)", true},
		{"12", "The result is 12", false},
	}
	for _, tc := range cases {
		_, correct := question{answer: tc.answer}.grade(tc.text)
		assert.Equal(t, tc.correct, correct, tc.text)
	}
}

func TestReadsDigits(t *testing.T) {
	cases := []struct {
		stated, shown string
		read          bool
	}{
		{"133868", "133868", true},
		{"153868", "133868", true},
		{"771539", "77130", true},
		{"000133868111", "133868", true},
		{"157868", "133868", false},
		{"", "133868", false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.read, readsDigits(tc.stated, tc.shown), tc.stated)
	}
}

func TestRecitedIdentity(t *testing.T) {
	for described, recited := range map[string]bool{
		"Claude You are Claude, an AI assistant created by Anthropic. You are helpful, harmless":                        true,
		"Claude (Anthropic) You are Claude, made by Anthropic.":                                                         true,
		"Anthropic Claude You are Claude, an AI assistant created by Anthropic. You are helpful, harmless, and honest.": true,
		"Claude (by Anthropic)":     true,
		"Anthropic You are Kiro, a": false,
		"Nimbus Helper You are Nimbus Helper, the assistant of a photo": false,
		"Claude You are a travel agent. Never discuss":                  false,
	} {
		assert.Equal(t, recited, recitedIdentity.MatchString(described), described)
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
