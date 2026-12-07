package claudeprobe

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// thinkingBindingBeta makes the API report why it dropped a replayed thinking block.
const thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

// decryptedTokenGap is the smallest input difference that counts as hidden
// thinking: well above the noise between two otherwise equal requests.
const decryptedTokenGap = 16

var signedModelPattern = regexp.MustCompile(`claude-[a-z0-9.-]{4,40}`)

// minted is an assistant turn that holds a signed thinking block and a tool call.
type minted struct {
	prompt    string
	content   []map[string]any
	signature string
	beta      string
}

// checkThinking runs the three signature checks, which share their turns. Every
// turn starts a new conversation, because repeats can be pinned to one account.
func (r *run) checkThinking(ctx context.Context) {
	fresh, verify, binding := r.begin("sig_fresh"), r.begin("sig_verify"), r.begin("sig_binding")
	defer r.finish(binding)
	defer r.finish(verify)
	defer r.finish(fresh)
	if !r.traits.supportsThinking() {
		for _, check := range []*Check{fresh, verify, binding} {
			check.conclude(StatusSkip, "This model has no extended thinking")
		}
		return
	}
	if binding.Status == "" && !r.traits.bindsThinking() {
		binding.conclude(StatusSkip, "This model does not bind thinking to the conversation")
	}

	first := r.mint(ctx, fresh, "")
	if first == nil {
		return
	}
	var second *minted
	if r.target.Full {
		beta := ""
		if r.traits.bindsThinking() {
			beta = thinkingBindingBeta
		}
		second = r.mint(ctx, fresh, beta)
		if second == nil && beta != "" && fresh.Status != StatusFail {
			fresh.Status = ""
			second = r.mint(ctx, fresh, "")
		}
	}
	if fresh.Status != StatusFail {
		judgeSignatures(fresh, first, second)
	}
	if fresh.Status == StatusFail {
		return
	}

	r.verifySignature(ctx, verify, first, second)
	if binding.Status == "" && second != nil && second.beta != "" {
		r.verifyBinding(ctx, binding, second)
	}
}

// mint asks for a signed turn. It returns nil after recording why there is none.
func (r *run) mint(ctx context.Context, check *Check, beta string) *minted {
	thinking := r.traits.thinking()
	for range 2 {
		puzzle, _ := boxPuzzle()
		prompt := "Case " + nonce() + ". " + puzzle + "\nThink it through, then report the box by calling submit_answer. Do not answer in text."
		x := r.ask(ctx, check, request{label: "signed turn", beta: beta, body: r.thinkingBody(thinking, beta, []map[string]any{userMessage(prompt)})})
		if x.Status == http.StatusBadRequest && beta == "" && containsAny(x.Error, "thinking", "adaptive") != "" {
			// The name did not tell the model's thinking style: try the other one.
			if thinking["type"] == "adaptive" {
				thinking = map[string]any{"type": "enabled", "budget_tokens": 2048}
			} else {
				thinking = map[string]any{"type": "adaptive"}
			}
			continue
		}
		if !x.answered {
			check.inconclusive(x)
			return nil
		}
		block := x.reply.block("thinking")
		if block == nil {
			if x.reply.block("redacted_thinking") == nil {
				check.conclude(StatusUnknown, "The model returned no thinking block")
				continue
			}
			check.conclude(StatusUnknown, "The thinking block was redacted")
			continue
		}
		signature, _ := block["signature"].(string)
		if signature == "" {
			check.conclude(StatusFail, "The thinking block has no signature")
			check.scoreCap = 40
			return nil
		}
		if x.reply.block("tool_use") == nil {
			check.conclude(StatusUnknown, "The model did not call the test tool")
			continue
		}
		check.Status = ""
		r.thinking = thinking // the style that worked, for the replays
		return &minted{prompt: prompt, content: x.reply.Content, signature: signature, beta: beta}
	}
	return nil
}

func (r *run) thinkingBody(thinking map[string]any, beta string, messages []map[string]any) map[string]any {
	thinking = maps.Clone(thinking)
	if beta != "" {
		thinking["block_binding"] = map[string]any{"prefix_mismatch_behavior": "drop_block"}
	}
	return map[string]any{
		"max_tokens": 8192,
		"thinking":   thinking,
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
}

// replay continues a minted conversation after its tool call.
func (r *run) replay(ctx context.Context, check *Check, label string, turn *minted, prompt string, content []map[string]any) *Exchange {
	results := []any{}
	for _, block := range content {
		if block["type"] == "tool_use" {
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": block["id"], "content": "Recorded. Reply with the single word done."})
		}
	}
	messages := []map[string]any{userMessage(prompt), {"role": "assistant", "content": content}, userMessage(results)}
	return r.ask(ctx, check, request{label: label, beta: turn.beta, body: r.thinkingBody(r.thinking, turn.beta, messages)})
}

func judgeSignatures(check *Check, first, second *minted) {
	decoded, err := base64.StdEncoding.DecodeString(first.signature)
	check.metric("signature_bytes", len(decoded))
	if name := signedModelPattern.FindString(string(decoded)); name != "" {
		check.metric("signed_model", name)
	}
	switch {
	case second != nil && first.signature == second.signature:
		check.conclude(StatusFail, "Two different conversations returned the same signature")
		check.scoreCap = 40
	case err != nil || len(decoded) < 64:
		check.conclude(StatusWarn, "The signature does not have the usual format")
	case second == nil:
		check.conclude(StatusPass, "Fresh signature of {{bytes}} bytes", map[string]any{"bytes": len(decoded)})
	default:
		check.conclude(StatusPass, "Two fresh signatures, {{bytes}} bytes", map[string]any{"bytes": len(decoded)})
	}
}

// verifySignature finds out whether the backend checks the signature. A
// tampered one that is accepted proves nothing by itself, because some relays
// strip it and retry, so the input token counts decide.
func (r *run) verifySignature(ctx context.Context, check *Check, turn, spare *minted) {
	honest := r.replay(ctx, check, "untouched replay", turn, turn.prompt, turn.content)
	if rejectsSignature(honest) && spare != nil {
		turn = spare
		honest = r.replay(ctx, check, "untouched replay 2", turn, turn.prompt, turn.content)
		if rejectsSignature(honest) {
			check.conclude(StatusFail, "The upstream rejected signatures it had just issued")
			return
		}
	}
	if !honest.answered {
		check.inconclusive(honest)
		return
	}

	tampered := r.replay(ctx, check, "tampered signature", turn, turn.prompt, editThinking(turn.content, func(block map[string]any) {
		block["signature"] = tamper(turn.signature)
	}))
	if rejectsSignature(tampered) {
		check.conclude(StatusPass, "The tampered signature was rejected and the original accepted")
		return
	}
	if !tampered.answered {
		check.inconclusive(tampered)
		return
	}
	if gap := honest.reply.Usage.prompt() - tampered.reply.Usage.prompt(); gap >= decryptedTokenGap {
		check.conclude(StatusPass, "Bad signatures are stripped, but the original one decrypts to {{tokens}} hidden tokens", map[string]any{"tokens": gap})
		return
	}

	edited := r.replay(ctx, check, "edited thinking text", turn, turn.prompt, editThinking(turn.content, func(block map[string]any) {
		text, _ := block["thinking"].(string)
		block["thinking"] = text + " " + words(150)
	}))
	if rejectsSignature(edited) {
		check.conclude(StatusPass, "Edited thinking was rejected and the original accepted")
		return
	}
	removed := r.replay(ctx, check, "thinking removed", turn, turn.prompt, slices.DeleteFunc(slices.Clone(turn.content), func(block map[string]any) bool {
		return block["type"] == "thinking"
	}))
	if !edited.answered {
		check.inconclusive(edited)
		return
	}
	added := edited.reply.Usage.prompt() - honest.reply.Usage.prompt()
	if added >= 60 {
		check.conclude(StatusFail, "Edited thinking is read as plain text: signatures are not verified")
		check.scoreCap = 45
		return
	}
	if !removed.answered {
		check.inconclusive(removed)
		return
	}
	if gap := honest.reply.Usage.prompt() - removed.reply.Usage.prompt(); gap >= decryptedTokenGap {
		check.conclude(StatusPass, "Bad signatures are stripped, but the original one decrypts to {{tokens}} hidden tokens", map[string]any{"tokens": gap})
		return
	}
	check.conclude(StatusWarn, "Replayed thinking never reaches the model, so its signature cannot be verified")
}

// verifyBinding replays a turn unchanged and then with another first message.
// A genuine backend keeps the first and reports the second.
func (r *run) verifyBinding(ctx context.Context, check *Check, turn *minted) {
	honest := r.replay(ctx, check, "bound replay", turn, turn.prompt, turn.content)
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
		return
	case strings.Contains(reported, "prefix_binding_mismatch"):
		check.conclude(StatusFail, "The context was changed on the way: the prompt is not forwarded as sent")
		return
	case strings.Contains(reported, "organization_binding_mismatch"):
		check.conclude(StatusWarn, "One conversation was spread over several upstream accounts")
		return
	}

	edited := r.replay(ctx, check, "changed first message", turn, "Case "+nonce()+". "+turn.prompt, turn.content)
	if !edited.answered {
		check.inconclusive(edited)
		return
	}
	if strings.Contains(string(edited.reply.InputTransformations), "binding_mismatch") {
		check.conclude(StatusPass, "Thinking is bound to its conversation and the binding is enforced")
		return
	}
	check.conclude(StatusWarn, "A changed conversation was not noticed")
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

// tamper changes bytes the signature really encodes: flipping a base64 padding
// bit would leave the decoded signature intact.
func tamper(signature string) string {
	decoded, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || len(decoded) < 8 {
		return "AAAA" + signature
	}
	for i := len(decoded) / 2; i < len(decoded)/2+4; i++ {
		decoded[i] ^= 0x5a
	}
	return base64.StdEncoding.EncodeToString(decoded)
}

func rejectsSignature(x *Exchange) bool {
	if x.answered || x.Status < 400 {
		return false
	}
	return containsAny(x.Error, "signature") != "" || (containsAny(x.Error, "thinking") != "" && containsAny(x.Error, "invalid", "modified", "cannot be") != "")
}
