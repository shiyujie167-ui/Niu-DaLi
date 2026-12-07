package claudeprobe

import (
	"context"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
)

var (
	weatherTool = map[string]any{
		"name": "get_weather", "description": "Current weather of a city.",
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}, "required": []string{"city"}},
	}
	cities = []string{"Lisbon", "Nairobi", "Osaka", "Quito", "Tallinn"}
)

func (r *run) checkTools(ctx context.Context, check *Check) {
	city, degrees := cities[rand.IntN(len(cities))], 41+rand.IntN(40)
	question := userMessage("Use the get_weather tool to look up the weather in " + city + ", then tell me the temperature.")
	x := r.ask(ctx, check, request{label: "tool call", body: map[string]any{"max_tokens": answerTokens, "tools": []any{weatherTool}, "messages": []any{question}}})
	if !x.answered {
		check.inconclusive(x)
		return
	}
	call := x.reply.block("tool_use")
	if call == nil {
		check.conclude(StatusFail, "The model did not call the test tool")
		return
	}
	input, _ := call["input"].(map[string]any)
	asked, _ := input["city"].(string)
	id, _ := call["id"].(string)
	check.expect("Arguments", strings.Contains(asked, city), StatusFail, city, asked)
	check.expect("id", strings.HasPrefix(id, "toolu_"), r.tolerance(), "toolu_…", id)
	check.expect("stop_reason", x.reply.StopReason == "tool_use", StatusFail, "tool_use", x.reply.StopReason)

	answer := r.ask(ctx, check, request{label: "tool result", body: map[string]any{"max_tokens": answerTokens, "tools": []any{weatherTool}, "messages": []any{
		question, map[string]any{"role": "assistant", "content": x.reply.Content},
		userMessage([]any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": fmt.Sprintf("%d degrees Fahrenheit", degrees)}}),
	}}})
	if answer.answered {
		check.expect("The tool result is used", strings.Contains(answer.reply.text(), fmt.Sprint(degrees)), StatusFail, fmt.Sprint(degrees), answer.reply.text())
	} else {
		check.Items = append(check.Items, Item{Name: "The tool result is used", Status: StatusUnknown, Actual: answer.outcome()})
	}
	check.judge()
	switch {
	case !strings.Contains(asked, city):
		check.conclude(StatusFail, "The tool call arrived with the wrong arguments")
	case !strings.HasPrefix(id, "toolu_") && check.Status != StatusUnknown:
		check.conclude(check.Status, "The tool call was rewritten by a relay: {{id}}", map[string]any{"id": truncate(id)})
	case check.Status == StatusPass:
		check.conclude(StatusPass, "Native tool call with correct arguments")
	}
}

// checkAgent tests the request fields agents rely on, which relays tend to drop.
func (r *run) checkAgent(ctx context.Context, check *Check) {
	first, second := cities[0], cities[2]
	both := []any{userMessage("Use the get_weather tool for both " + first + " and " + second + ", calling it for both at once.")}
	var parallel, single, forbidden, structured *Exchange
	var wg sync.WaitGroup
	wg.Go(func() {
		parallel = r.ask(ctx, check, request{label: "two tool calls", body: map[string]any{"max_tokens": answerTokens, "tools": []any{weatherTool}, "messages": both}})
	})
	wg.Go(func() {
		single = r.ask(ctx, check, request{label: "one tool call at a time", body: map[string]any{
			"max_tokens": answerTokens, "tools": []any{weatherTool}, "tool_choice": map[string]any{"type": "auto", "disable_parallel_tool_use": true}, "messages": both,
		}})
	})
	wg.Go(func() {
		forbidden = r.ask(ctx, check, request{label: "tools forbidden", body: map[string]any{
			"max_tokens": answerTokens, "tools": []any{weatherTool}, "tool_choice": map[string]any{"type": "none"}, "messages": both,
		}})
	})
	wg.Go(func() {
		if r.traits.version > 0 && r.traits.version < 45 {
			return
		}
		structured = r.ask(ctx, check, request{label: "structured output", body: map[string]any{
			"max_tokens": answerTokens, "messages": []any{userMessage("Tell me about Lisbon.")},
			"output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"probe_city", "probe_coastal"},
				"properties": map[string]any{"probe_city": map[string]any{"type": "string"}, "probe_coastal": map[string]any{"type": "boolean"}},
			}}},
		}})
	})
	wg.Wait()

	calls := func(x *Exchange) string { return fmt.Sprintf("%d tool_use", len(x.reply.blocks("tool_use"))) }
	for _, condition := range []struct {
		name, expected string
		x              *Exchange
		met            func(x *Exchange) bool
		actual         func(x *Exchange) string
	}{
		{"Parallel tool calls", "2 tool_use", parallel, func(x *Exchange) bool { return len(x.reply.blocks("tool_use")) == 2 }, calls},
		{"disable_parallel_tool_use", "1 tool_use", single, func(x *Exchange) bool { return len(x.reply.blocks("tool_use")) == 1 }, calls},
		{"tool_choice: none", "0 tool_use", forbidden, func(x *Exchange) bool { return x.reply.block("tool_use") == nil }, calls},
		{"Structured output", "{probe_city, probe_coastal}", structured, func(x *Exchange) bool {
			var fields map[string]any
			return common.UnmarshalJsonStr(x.reply.text(), &fields) == nil && len(fields) == 2 && fields["probe_city"] != nil && fields["probe_coastal"] != nil
		}, func(x *Exchange) string { return x.reply.text() }},
	} {
		switch {
		case condition.x == nil:
		case condition.x.answered:
			check.expect(condition.name, condition.met(condition.x), r.tolerance(), condition.expected, condition.actual(condition.x))
		case condition.x.Status == http.StatusBadRequest:
			check.expect(condition.name, false, r.tolerance(), condition.expected, condition.x.outcome())
		default:
			check.Items = append(check.Items, Item{Name: condition.name, Status: StatusUnknown, Expected: condition.expected, Actual: condition.x.outcome()})
		}
	}
	check.judge()
}

func (r *run) checkVision(ctx context.Context, check *Check) {
	code := randomDigits(6)
	x := r.ask(ctx, check, request{label: "image", body: map[string]any{"max_tokens": answerTokens, "messages": []any{userMessage([]any{
		imageBlock("image/png", digitsPNG(code, 640, 200)), map[string]any{"type": "text", "text": "Which six digits does the image show? Reply with the digits only."},
	})}}})
	if !x.answered {
		if x.Status == http.StatusBadRequest {
			check.conclude(StatusFail, "Images are refused: {{error}}", map[string]any{"error": x.Error})
			return
		}
		check.inconclusive(x)
		return
	}
	check.expect("Digits in the image", readsDigits(digitsOf(x.reply.text()), code), StatusFail, code, x.reply.text())
	if check.Items[0].Status == StatusPass {
		check.conclude(StatusPass, "The model reads images")
		return
	}
	check.conclude(StatusFail, "The model did not read the image: {{stated}} instead of {{expected}}", map[string]any{"stated": truncate(x.reply.text()), "expected": code})
}

func (r *run) checkPDF(ctx context.Context, check *Check) {
	written, drawn := randomDigits(7), randomDigits(5)
	x := r.ask(ctx, check, request{label: "PDF", body: map[string]any{"max_tokens": answerTokens, "messages": []any{userMessage([]any{
		map[string]any{"type": "document", "source": map[string]any{"type": "base64", "media_type": "application/pdf", "data": base64.StdEncoding.EncodeToString(codesPDF(written, drawn))}},
		map[string]any{"type": "text", "text": "Page 1 states a written code and page 2 shows five large digits. Reply with the code and the digits only, on two lines."},
	})}}})
	if !x.answered {
		if x.Status == http.StatusBadRequest {
			check.conclude(StatusFail, "PDF files are refused: {{error}}", map[string]any{"error": x.Error})
			return
		}
		check.inconclusive(x)
		return
	}
	found := digitsOf(x.reply.text())
	check.metric("input_tokens", x.reply.Usage.prompt())
	check.expect("Text of page 1", strings.Contains(found, written), StatusFail, written, x.reply.text())
	check.expect("Drawing on page 2", readsDigits(strings.Replace(found, written, "", 1), drawn), r.tolerance(), drawn, x.reply.text())
	check.judge()
	if check.Status == StatusWarn {
		check.conclude(StatusWarn, "Only the text of PDF files is read, not what their pages show")
	}
}

// readsDigits reports whether the stated digits were read from a picture of the
// shown ones. Small models misread one, which no guess comes close to.
func readsDigits(stated, shown string) bool {
	if len(stated) > len(shown)+1 {
		return strings.Contains(stated, shown)
	}
	// common[j] is how many digits the two share in order, up to shown[:j].
	common := make([]int, len(shown)+1)
	for i := range stated {
		diagonal := 0
		for j := range shown {
			above := common[j+1]
			common[j+1] = max(above, common[j])
			if stated[i] == shown[j] {
				common[j+1] = diagonal + 1
			}
			diagonal = above
		}
	}
	return common[len(shown)] >= len(shown)-1
}

func digitsOf(text string) string {
	return strings.Map(func(char rune) rune {
		if char < '0' || char > '9' {
			return -1
		}
		return char
	}, text)
}

// checkBadImage sends images that only a backend that really decodes them can
// refuse.
func (r *run) checkBadImage(ctx context.Context, check *Check) {
	good := digitsPNG("7", 64, 64)
	invalid := imageBlock("image/png", nil)
	invalid["source"].(map[string]any)["data"] = "%%% not base64 %%%"
	for _, broken := range []struct {
		name  string
		block map[string]any
	}{
		{"Not base64", invalid},
		{"Not an image", imageBlock("image/png", []byte(words(40)))},
		{"Cut off", imageBlock("image/png", good[:len(good)/2])},
		{"Wrong media type", imageBlock("image/jpeg", good)},
	} {
		x := r.ask(ctx, check, request{label: broken.name, body: map[string]any{"max_tokens": 16, "messages": []any{userMessage([]any{broken.block, map[string]any{"type": "text", "text": "Hi"}})}}})
		status := StatusUnknown
		switch {
		case x.Status == http.StatusBadRequest:
			status = StatusPass
		case x.answered:
			status = r.tolerance()
			if broken.name == "Not base64" || broken.name == "Not an image" {
				status = StatusFail
			}
		}
		check.Items = append(check.Items, Item{Name: broken.name, Status: status, Expected: "HTTP 400", Actual: x.outcome()})
	}
	check.judge()
	if check.Status == StatusPass {
		check.conclude(StatusPass, "All {{total}} broken images were refused", map[string]any{"total": len(check.Items)})
	}
}

// checkContext hides three codes in a long prompt. A relay that truncates or
// compresses the context loses some of them.
func (r *run) checkContext(ctx context.Context, check *Check) {
	const lines = 600
	codes := []string{nonce(), nonce(), nonce()}
	places := []int{lines / 20, lines / 2, lines - lines/20}
	labels := []string{"north", "middle", "south"}
	var log strings.Builder
	for line := range lines {
		if i := slices.Index(places, line); i >= 0 {
			fmt.Fprintf(&log, "Record %03d: the code of the %s vault is %s.\n", line, labels[i], codes[i])
			continue
		}
		fmt.Fprintf(&log, "Record %03d: %s\n", line, words(9))
	}
	x := r.ask(ctx, check, request{label: "long context", body: map[string]any{
		"max_tokens": answerTokens,
		"messages":   []any{userMessage("Inventory log:\n" + log.String() + "\nWhat are the codes of the north, middle and south vaults? Reply with the three codes only.")},
	}})
	if !x.answered {
		check.inconclusive(x)
		return
	}
	text, found := x.reply.text(), 0
	for i, code := range codes {
		present := strings.Contains(text, code)
		if present {
			found++
		}
		check.expect([]string{"Marker at the start", "Marker in the middle", "Marker at the end"}[i], present, StatusFail, code, "")
	}
	tokens := x.reply.Usage.prompt()
	check.metric("input_tokens", tokens)
	check.expect("usage.input_tokens", tokens >= lines*10, StatusFail, fmt.Sprintf("≥ %d", lines*10), fmt.Sprint(tokens))
	switch {
	case found < len(codes):
		check.conclude(StatusFail, "The long context was cut: {{found}} of 3 markers found", map[string]any{"found": found})
	case tokens > 0 && tokens < lines*10:
		check.conclude(StatusWarn, "All markers were found, but only {{tokens}} tokens were billed", map[string]any{"tokens": tokens})
	default:
		check.conclude(StatusPass, "All 3 markers found in {{tokens}} tokens", map[string]any{"tokens": tokens})
	}
}
