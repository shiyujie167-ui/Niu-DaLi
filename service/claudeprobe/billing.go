package claudeprobe

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// checkTokenizer bills the same text at one, two and three times its length.
// The steps must be equal, and within what a Claude tokenizer can produce.
func (r *run) checkTokenizer(ctx context.Context, check *Check) {
	const step = 120
	var counts [3]int
	for i := range counts {
		x := r.ask(ctx, check, request{label: fmt.Sprintf("%d words", step*(i+1)), body: map[string]any{
			"max_tokens": 1, "messages": []any{userMessage(strings.Repeat(" apple", step*(i+1)))},
		}})
		if !x.answered {
			check.inconclusive(x)
			return
		}
		counts[i] = x.reply.Usage.prompt()
	}
	first, second := counts[1]-counts[0], counts[2]-counts[1]
	perWord := float64(counts[2]-counts[0]) / (2 * step)
	check.metric("input_tokens", counts)
	check.metric("tokens_per_word", math.Round(perWord*100)/100)

	counted := r.ask(ctx, check, request{label: "token count endpoint", countTokens: true, body: map[string]any{
		"messages": []any{userMessage(strings.Repeat(" apple", 3*step))},
	}})
	trend := fmt.Sprintf("%d → %d → %d", counts[0], counts[1], counts[2])
	linear := first > 0 && math.Abs(float64(first-second)) <= 2+0.02*float64(first)
	lowest, highest, strange := 0.8, 2.5, StatusWarn
	if _, measured := r.traits.tokenizer(); measured > 0 {
		// The tokenizer of a known model gives this exactly.
		lowest, highest, strange = float64(measured)-0.05, float64(measured)+0.05, StatusFail
	}
	check.expect("Not inflated", perWord <= highest, StatusFail, fmt.Sprintf("≤ %.2f tokens/word", highest), fmt.Sprintf("%.2f", perWord))
	check.expect("Not another tokenizer", perWord >= lowest, strange, fmt.Sprintf("≥ %.2f tokens/word", lowest), fmt.Sprintf("%.2f", perWord))
	check.expect("Linear growth", linear, StatusFail, "+n → +n", trend)
	if counted.answered {
		check.expect("Token count endpoint", math.Abs(float64(counted.inputs-counts[2])) <= 8+0.02*float64(counts[2]), StatusWarn, fmt.Sprint(counted.inputs), fmt.Sprint(counts[2]))
	}
	check.judge()
	params := map[string]any{"ratio": fmt.Sprintf("%.2f", perWord), "counts": trend, "billed": counts[2], "counted": counted.inputs}
	switch {
	case perWord > highest:
		check.conclude(StatusFail, "Token counts are inflated: {{ratio}} tokens per word", params)
		check.scoreCap = redLine
	case !linear:
		check.conclude(StatusFail, "Token counts do not grow linearly: {{counts}}", params)
	case perWord < lowest:
		check.conclude(strange, "Unusual tokenizer: {{ratio}} tokens per word", params)
	case check.Status == StatusWarn:
		check.conclude(StatusWarn, "Billed {{billed}} tokens where the count endpoint says {{counted}}", params)
	default:
		check.conclude(StatusPass, "Token counts are linear: {{ratio}} tokens per word", params)
	}
}

func (r *run) checkUsage(ctx context.Context, check *Check) {
	const limit = 24
	limited := r.ask(ctx, check, request{label: "output limit", body: map[string]any{
		"max_tokens": limit, "messages": []any{userMessage("Write the numbers from one to fifty in English words.")},
	}})
	if !limited.answered {
		check.inconclusive(limited)
		return
	}
	check.expect("max_tokens", limited.reply.Usage.OutputTokens <= limit, StatusFail, fmt.Sprint(limit), fmt.Sprint(limited.reply.Usage.OutputTokens))
	if limited.reply.StopReason == "max_tokens" {
		check.expect("Output tokens not undercounted", limited.reply.Usage.OutputTokens >= limit, StatusWarn, fmt.Sprint(limit), fmt.Sprint(limited.reply.Usage.OutputTokens))
	}
	check.expect("stop_reason", limited.reply.StopReason == "max_tokens", StatusFail, "max_tokens", limited.reply.StopReason)

	sentence := strings.TrimSpace(words(60))
	copied := r.ask(ctx, check, request{label: "copied text", body: map[string]any{
		"max_tokens": answerTokens, "messages": []any{userMessage("Copy this text exactly, with nothing before or after it:\n" + sentence)},
	}})
	// Thinking is billed as output too, so only a reply without it can be compared.
	if copied.answered && strings.Contains(copied.reply.text(), sentence) && copied.reply.block("thinking") == nil {
		check.expect("Output tokens", copied.reply.Usage.OutputTokens <= 200, StatusWarn, "≤ 200", fmt.Sprint(copied.reply.Usage.OutputTokens))
	}
	if stream := r.checks["stream"]; stream != nil {
		plain, streamed := r.checks["connect"].Evidence, stream.Evidence
		for _, x := range plain {
			if x.Label == "plain request" && x.answered && len(streamed) > 0 && streamed[0].answered {
				a, b := x.reply.Usage.prompt(), streamed[0].reply.Usage.prompt()
				check.expect("Same price plain and streamed", max(a, b)-min(a, b) <= 1, StatusFail, fmt.Sprint(a), fmt.Sprint(b))
			}
		}
	}
	check.judge()
	if check.Status == StatusPass {
		check.conclude(StatusPass, "Usage is consistent and the output limit is respected")
	}
}

func (r *run) cacheRequest(label, text, ttl string) request {
	control := map[string]any{"type": "ephemeral"}
	if ttl != "" {
		control["ttl"] = ttl
	}
	return request{label: label, body: map[string]any{
		"max_tokens": 16,
		"system":     []any{map[string]any{"type": "text", "text": text, "cache_control": control}},
		"messages":   []any{userMessage("Reply with ok.")},
	}}
}

func (r *run) checkCache(ctx context.Context, check *Check) {
	short := r.ask(ctx, check, r.cacheRequest("below the minimum", "Reference "+nonce()+". "+words(150), ""))
	if !short.answered {
		check.inconclusive(short)
		return
	}
	cached := short.reply.Usage.CacheCreationInputTokens + short.reply.Usage.CacheReadInputTokens
	check.expect("Short prompt is not cached", cached == 0, StatusFail, "0", fmt.Sprint(cached))
	r.checkCacheLifetime(ctx, check, "")
}

func (r *run) checkHourCache(ctx context.Context, check *Check) {
	r.checkCacheLifetime(ctx, check, "1h")
}

// checkCacheLifetime writes a new prompt to the cache and reads it back.
func (r *run) checkCacheLifetime(ctx context.Context, check *Check, ttl string) {
	text := "Reference " + nonce() + ". " + words(r.traits.cacheableWords())
	write := r.ask(ctx, check, r.cacheRequest("cache write", text, ttl))
	if !write.answered {
		check.inconclusive(write)
		return
	}
	written, early := write.reply.Usage.CacheCreationInputTokens, write.reply.Usage.CacheReadInputTokens
	check.metric("written", written)
	check.expect("New prompt is written", written > 0, StatusFail, "> 0", fmt.Sprint(written))
	check.expect("New prompt reads nothing", early == 0, StatusFail, "0", fmt.Sprint(early))
	downgraded := false
	if split := write.reply.Usage.CacheCreation; split != nil && written > 0 {
		downgraded = ttl == "1h" && split.OneHour == 0
		check.expect("Kept as long as asked", !downgraded && (ttl == "1h" || split.OneHour == 0), StatusFail, map[string]string{"": "5m", "1h": "1h"}[ttl], fmt.Sprintf("5m: %d, 1h: %d", split.FiveMinutes, split.OneHour))
	} else if ttl == "1h" && written > 0 {
		check.expect("Kept as long as asked", false, StatusWarn, "cache_creation.ephemeral_1h_input_tokens", "–")
	}

	read := 0
	for attempt := range 2 {
		x := r.ask(ctx, check, r.cacheRequest(fmt.Sprintf("cache read %d", attempt+1), text, ttl))
		if !x.answered {
			check.inconclusive(x)
			return
		}
		if read = x.reply.Usage.CacheReadInputTokens; read > 0 {
			break
		}
	}
	check.metric("read", read)
	check.expect("Same prompt is read", read > 0, StatusFail, fmt.Sprint(written), fmt.Sprint(read))
	if read > 0 && written > 0 {
		check.expect("As much read as written", math.Abs(float64(read-written)) <= 0.02*float64(written)+4, StatusWarn, fmt.Sprint(written), fmt.Sprint(read))
	}
	check.judge()
	params := map[string]any{"written": written, "read": read, "tokens": early}
	switch {
	case early > 0:
		check.conclude(StatusFail, "A prompt that was never sent before read {{tokens}} tokens from the cache", params)
	case written == 0 && read == 0:
		check.conclude(StatusFail, "Prompt caching does not work")
	case downgraded:
		check.conclude(StatusFail, "The 1-hour cache was asked for, but the 5-minute one was written")
	case read == 0:
		check.conclude(StatusFail, "The cache is written but never read: requests probably rotate between accounts")
	case check.Status == StatusPass:
		check.conclude(StatusPass, "The cache works: {{written}} tokens written, {{read}} read", params)
	}
}

const (
	billedImageWidth  = 1288
	billedImageHeight = 896
	// billedImageTokens is the price of that image on every Claude model: one
	// token for each started 28 × 28 pixel patch.
	billedImageTokens = 1472
)

func (r *run) checkImageBilling(ctx context.Context, check *Check) {
	const prompt = "Reply with ok."
	plain := r.ask(ctx, check, request{label: "without the image", body: map[string]any{"max_tokens": 16, "messages": []any{userMessage(prompt)}}})
	pictured := r.ask(ctx, check, request{label: "with the image", body: map[string]any{"max_tokens": 16, "messages": []any{userMessage([]any{
		imageBlock("image/png", digitsPNG("", billedImageWidth, billedImageHeight)), map[string]any{"type": "text", "text": prompt},
	})}}})
	for _, x := range []*Exchange{plain, pictured} {
		if !x.answered {
			check.inconclusive(x)
			return
		}
	}
	tokens := pictured.reply.Usage.prompt() - plain.reply.Usage.prompt()
	check.metric("image_tokens", tokens)
	params := map[string]any{"tokens": tokens, "expected": billedImageTokens}
	check.expect("1288 × 896 image", tokens >= billedImageTokens-8 && tokens <= billedImageTokens+12, StatusFail, fmt.Sprint(billedImageTokens), fmt.Sprint(tokens))
	check.judge()
	if check.Status == StatusFail {
		check.conclude(StatusFail, "The test image was billed as {{tokens}} tokens instead of {{expected}}", params)
		return
	}
	check.conclude(StatusPass, "The test image was billed as {{tokens}} tokens, as documented", params)
}
