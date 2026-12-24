package service

import (
	"cmp"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/gin-gonic/gin"
)

// claudeBilledRefusals are the stop_details categories Anthropic bills when the
// model refused before any output. Any other category, null or none is free:
// https://platform.claude.com/docs/en/build-with-claude/refusals-and-fallback/pricing
var claudeBilledRefusals = []string{"bio", "frontier_llm", "reasoning_extraction"}

// Why a refusal before any output was not charged.
const (
	claudeFreeCategory   = "category_not_billed"
	claudeFreeOverWindow = "input_over_context_window"
)

// What was charged when the reported input exceeds the context window.
const (
	claudeOverWindowNotCharged = "not_charged"
	claudeOverWindowScaled     = "scaled_to_estimate"
	claudeOverWindowCapped     = "capped_to_window"
	claudeOverWindowKept       = "kept_reported"
)

// claudeCharge is what a Claude reply may be charged for, whatever usage the
// upstream reports.
type claudeCharge struct {
	// freeReason is set when a refusal before any output is not charged.
	freeReason string
	// overWindowAction is set when the reported input exceeds what the model
	// calls of this reply could have read, and names what was charged instead.
	overWindowAction string
	reportedInput    int
	chargedInput     int
	window           int
	calls            int
	// reported is the settlement at the upstream's own numbers.
	reported textQuotaSummary
}

func (c claudeCharge) free() bool { return c.freeReason != "" }

// claudeContextWindow returns the most input tokens one call of a Claude model
// can read, or 0 for another model. Names may carry a cloud prefix, a date, a
// suffix or dots ("us.anthropic.claude-opus-4-5-20251101-v1:0", "claude-opus-4.5").
// Sonnet 4 and 4.5 are not listed as 200K models because they had a 1M beta.
// An unknown Claude model gets 1M, the window of every model since Opus 4.6.
func claudeContextWindow(modelName string) int {
	name := strings.NewReplacer(".", "-", "@", "-").Replace(strings.ToLower(modelName))
	if !strings.Contains(name, "claude") {
		return 0
	}
	for _, small := range []string{
		"claude-haiku-4-5", "claude-opus-4-5", "claude-opus-4-1", "claude-opus-4-0", "claude-opus-4-2025",
		"claude-3-", "claude-2-", "claude-instant",
	} {
		if strings.Contains(name, small) {
			return 200_000
		}
	}
	return 1_000_000
}

// reviewClaudeCharge decides what a Claude reply may be charged for and returns
// the usage to settle. Input that cannot fit the context window is scaled down,
// each category alike, to the local estimate, or to the window when there is no
// lower estimate. It never raises a count. The given usage is not modified.
func reviewClaudeCharge(relayInfo *relaycommon.RelayInfo, usage *dto.Usage) (claudeCharge, *dto.Usage) {
	reply := relayInfo.ClaudeReply
	// The upstream may name another model than the client asked for, so the
	// larger window counts. Other vendors' models can speak the Claude protocol
	// too, and Anthropic's rules say nothing about them.
	window := max(claudeContextWindow(relayInfo.OriginModelName), claudeContextWindow(relayInfo.GetUpstreamModelName()))
	if window == 0 {
		return claudeCharge{}, usage
	}
	var charge claudeCharge
	if reply.RefusedBeforeOutput() && !slices.Contains(claudeBilledRefusals, reply.RefusalCategory) {
		charge.freeReason = claudeFreeCategory
	}
	if usage == nil || usageSemanticFromUsage(relayInfo, usage) != "anthropic" {
		return charge, usage
	}
	calls := 1 + reply.HostedSteps
	limit := window * calls
	// Summed as floats, because upstream counts can be large enough to wrap.
	reported := float64(max(usage.PromptTokens, 0))
	// OpenRouter counts cache reads and writes in the prompt already.
	if relayInfo.GetChannelType() != constant.ChannelTypeOpenRouter {
		cacheWrites := max(float64(usage.PromptTokensDetails.CacheCreationTokensTotal()),
			float64(max(usage.ClaudeCacheCreation5mTokens, 0))+float64(max(usage.ClaudeCacheCreation1hTokens, 0)))
		reported += float64(max(usage.PromptTokensDetails.CachedTokens, 0)) + cacheWrites
	}
	if reported <= float64(limit) {
		return charge, usage
	}

	charge.reportedInput, charge.window, charge.calls = common.QuotaFromFloat(reported), window, calls
	if reply.RefusedBeforeOutput() {
		charge.freeReason = cmp.Or(charge.freeReason, claudeFreeOverWindow)
		charge.overWindowAction = claudeOverWindowNotCharged
		return charge, usage
	}
	charge.overWindowAction, charge.chargedInput = claudeOverWindowCapped, limit
	if estimate := relayInfo.GetEstimatePromptTokens() * calls; estimate > 0 && estimate < limit {
		charge.overWindowAction, charge.chargedInput = claudeOverWindowScaled, estimate
	}

	ratio := float64(charge.chargedInput) / reported
	scaled := *usage
	// The snapshot and the upstream's cost still describe the reported counts.
	scaled.BillingUsage, scaled.Cost = nil, 0
	for _, count := range []*int{
		&scaled.PromptTokens, &scaled.InputTokens, &scaled.PromptCacheHitTokens,
		&scaled.PromptTokensDetails.CachedTokens, &scaled.PromptTokensDetails.CachedCreationTokens,
		&scaled.PromptTokensDetails.CacheWriteTokens, &scaled.PromptTokensDetails.CacheCreationInputTokens,
		&scaled.PromptTokensDetails.TextTokens, &scaled.PromptTokensDetails.AudioTokens, &scaled.PromptTokensDetails.ImageTokens,
		&scaled.ClaudeCacheCreation5mTokens, &scaled.ClaudeCacheCreation1hTokens,
	} {
		*count = common.QuotaFromFloat(float64(max(*count, 0)) * ratio)
	}
	scaled.TotalTokens = scaled.PromptTokens + scaled.CompletionTokens
	return charge, &scaled
}

// settleClaudeText settles a text reply under reviewClaudeCharge. The charge never
// exceeds the one at the reported numbers: when scaled input would not cost less,
// as under a per-request price or a tier that costs more for short input, the
// reported usage is settled.
func settleClaudeText(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, usage *dto.Usage) (claudeCharge, textSettlement) {
	clamp := relayInfo.QuotaClamp
	settlement := settleTextUsage(ctx, relayInfo, usage)
	charge, limitedUsage := reviewClaudeCharge(relayInfo, usage)
	charge.reported = settlement.summary
	if charge.chargedInput > 0 {
		reportedClamp := relayInfo.QuotaClamp
		relayInfo.QuotaClamp = clamp
		limited := settleTextUsage(ctx, relayInfo, limitedUsage)
		if limited.summary.Quota < settlement.summary.Quota {
			settlement = limited
		} else {
			relayInfo.QuotaClamp = reportedClamp
			charge.overWindowAction, charge.chargedInput = claudeOverWindowKept, charge.reportedInput
		}
	}
	if charge.free() {
		settlement.summary.Quota = 0
	}
	return charge, settlement
}

// attachClaudeCharge records the decision under other.admin_info:
// claude_compaction_input_tokens for a conversation summarized before the reply,
// claude_refusal for a refusal, and claude_usage_anomaly, with a
// request-correlated warning, for input over the context window. The latter keeps
// the reported counts, because the log's own columns then hold the charged ones.
func attachClaudeCharge(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, other *model.LogOther, charge claudeCharge, quota int) {
	reply := relayInfo.ClaudeReply
	estimate := relayInfo.GetEstimatePromptTokens()
	reported := charge.reported
	// The client saw only the reply's own counts, so the log must explain the rest.
	if reply.CompactionInput > 0 {
		other.SetAdmin("claude_compaction_input_tokens", reply.CompactionInput)
	}
	if reply.Refused {
		refusal := map[string]any{
			"category":               cmp.Or(reply.RefusalCategory, "missing"),
			"before_output":          !reply.HasOutput,
			"billable":               !charge.free(),
			"estimated_input_tokens": estimate,
		}
		if charge.free() {
			refusal["free_reason"] = charge.freeReason
			refusal["reported_quota"] = reported.Quota
		}
		other.SetAdmin("claude_refusal", refusal)
	}
	if charge.overWindowAction == "" {
		return
	}
	other.SetAdmin("claude_usage_anomaly", map[string]any{
		"kind":                   "input_over_context_window",
		"action":                 charge.overWindowAction,
		"needs_review":           true,
		"input_tokens":           charge.reportedInput,
		"charged_input_tokens":   charge.chargedInput,
		"context_window":         charge.window,
		"model_calls":            charge.calls,
		"estimated_input_tokens": estimate,
		"reported_quota":         reported.Quota,
		"reported_usage": map[string]any{
			"input_tokens":          reported.PromptTokens,
			"cache_read_tokens":     reported.CacheTokens,
			"cache_write_tokens":    cacheWriteTokensTotal(reported),
			"cache_write_1h_tokens": reported.CacheCreationTokens1h,
			"output_tokens":         reported.CompletionTokens,
		},
	})
	logger.LogWarn(ctx, common.LogText("claude_usage_anomaly: reported input exceeds the context window: action=%s input=%d charged=%d window=%d calls=%d estimated=%d refused=%t quota=%d reported_quota=%d user=%d channel=%d model=%s",
		charge.overWindowAction, charge.reportedInput, charge.chargedInput, charge.window, charge.calls, estimate, reply.Refused, quota, reported.Quota, relayInfo.UserId, relayInfo.GetChannelID(), relayInfo.OriginModelName))
}
