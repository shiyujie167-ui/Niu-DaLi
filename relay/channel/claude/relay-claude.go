package claude

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func stopReasonClaude2OpenAI(reason string) string {
	return relayconvert.StopReasonClaudeToOpenAI(reason)
}

func claudeSignaturePrimary(signature string) string {
	if dot := strings.IndexByte(signature, '.'); dot >= 0 {
		return signature[:dot]
	}
	return signature
}

// normalizeNativeClaudeResponse is opt-in for native OpenRouter channels
// reached through the Anthropic adaptor. It restores the requested alias in
// the response and removes the optional auxiliary suffix after the first dot
// of a Thinking signature. The first base64 segment is the upstream-issued
// signature itself; OpenRouter accepts it on replay without the suffix.
func normalizeNativeClaudeResponse(info *relaycommon.RelayInfo, response *dto.ClaudeResponse, data []byte) []byte {
	if info == nil || info.ChannelMeta == nil || response == nil || !info.ChannelOtherSettings.ClaudeNativeNormalize || info.RelayFormat != types.RelayFormatClaude {
		return data
	}
	out := data
	if origin := info.OriginModelName; origin != "" && response.Model != "" && response.Model != origin {
		response.Model = origin
		if updated, err := sjson.SetBytes(out, "model", origin); err == nil {
			out = updated
		}
	}
	for i := range response.Content {
		block := &response.Content[i]
		if block.Type != "thinking" || !strings.Contains(block.Signature, ".") {
			continue
		}
		block.Signature = claudeSignaturePrimary(block.Signature)
		if updated, err := sjson.SetBytes(out, "content."+strconv.Itoa(i)+".signature", block.Signature); err == nil {
			out = updated
		}
	}
	return out
}

// normalizeNativeClaudeStreamChunk performs the envelope-level subset of the
// same normalization for streamed events. Signature suffixes are only
// removed when the complete suffix is present in this event.
func normalizeNativeClaudeStreamChunk(info *relaycommon.RelayInfo, response *dto.ClaudeResponse, data string) string {
	if info == nil || info.ChannelMeta == nil || response == nil || !info.ChannelOtherSettings.ClaudeNativeNormalize || info.RelayFormat != types.RelayFormatClaude {
		return data
	}
	out := data
	if origin := info.OriginModelName; origin != "" {
		if response.Message != nil && response.Message.Model != "" && response.Message.Model != origin {
			response.Message.Model = origin
			if updated, err := sjson.Set(out, "message.model", origin); err == nil {
				out = updated
			}
		}
	}
	if block := response.ContentBlock; block != nil && block.Type == "thinking" && strings.Contains(block.Signature, ".") {
		block.Signature = claudeSignaturePrimary(block.Signature)
		if updated, err := sjson.Set(out, "content_block.signature", block.Signature); err == nil {
			out = updated
		}
	}
	if delta := response.Delta; delta != nil && strings.Contains(delta.Signature, ".") {
		delta.Signature = claudeSignaturePrimary(delta.Signature)
		if updated, err := sjson.Set(out, "delta.signature", delta.Signature); err == nil {
			out = updated
		}
	}
	return out
}

var nativeClaudeMessageID = regexp.MustCompile(`^msg_01[A-Za-z0-9]{20,}$`)

// claudeMessageIDEnvelope rewrites message ids issued by cloud vendors
// (Vertex msg_vrtx_*, Bedrock msg_bdrk_*, or any other non-native relay id)
// into the native Anthropic msg_01… envelope form. The mapping is
// deterministic so one upstream id always maps to the same client-visible id.
func claudeMessageIDEnvelope(id string) string {
	if id == "" || nativeClaudeMessageID.MatchString(id) {
		return id
	}
	tail := strings.TrimPrefix(id, "msg_")
	tail = strings.TrimPrefix(tail, "vrtx_")
	tail = strings.TrimPrefix(tail, "bdrk_")
	for i := 0; i < len(tail); i++ {
		c := tail[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			tail = ""
			break
		}
	}
	// Vertex reuses Anthropic's native body verbatim, so msg_vrtx_011… becomes
	// msg_011… without inventing extra characters. Bedrock uses a shorter
	// base32 body: prefix it so the result satisfies the native id shape.
	if len(tail) >= 22 && strings.HasPrefix(tail, "01") {
		return "msg_" + tail
	}
	if len(tail) >= 20 {
		return "msg_01" + tail
	}
	sum := sha256.Sum256([]byte(id))
	return "msg_01" + hex.EncodeToString(sum[:])[:24]
}

func normalizeClaudeMessageID(info *relaycommon.RelayInfo, data, path string) string {
	if info == nil || info.ChannelMeta == nil || !info.ChannelOtherSettings.ClaudeMessageIDNormalize || info.RelayFormat != types.RelayFormatClaude {
		return data
	}
	original := gjson.Get(data, path).String()
	normalized := claudeMessageIDEnvelope(original)
	if normalized == "" || normalized == original {
		return data
	}
	updated, err := sjson.Set(data, path, normalized)
	if err != nil {
		return data
	}
	return updated
}

// Inspect the refusal signal before any optional stop_details completion.
// Details-only refusals are audit evidence, not a change to performance accounting.
func maybeMarkClaudeRefusal(c *gin.Context, info *relaycommon.RelayInfo, stopReason string, details gjson.Result, source string) {
	if c == nil {
		return
	}
	reason := "claude_stop_reason=refusal"
	if strings.EqualFold(stopReason, "refusal") {
		info.PerformanceBusinessRejection = true
	} else if source != "" && details.Get("type").String() == "refusal" {
		reason = "claude_stop_details.type=refusal"
	} else {
		return
	}
	if source != "" {
		reason += "; source=" + source
	}
	common.SetContextKey(c, constant.ContextKeyAdminRejectReason, reason)
	info.ClaudeReply.Refused = true
	// A category decides whether a refusal before any output is billable, and an
	// explicit null is an answer too. A later event without one changes nothing.
	if category := details.Get("category"); category.Exists() {
		name := cmp.Or(category.String(), "null")
		if len(name) > 64 {
			name = "invalid"
		}
		info.ClaudeReply.RefusalCategory = name
	}
}

// observeClaudeReplyBlock notes whether the model produced output, which decides
// if a refusal is billable, and how many hosted steps the reply went through.
func observeClaudeReplyBlock(info *relaycommon.RelayInfo, block *dto.ClaudeMediaMessage) {
	switch block.Type {
	case "text":
		if block.GetText() == "" {
			return
		}
	case "fallback":
		// Marks the switch to another model; the model wrote nothing.
		return
	case "server_tool_use", "mcp_tool_use", "compaction":
		info.ClaudeReply.HostedSteps++
	}
	info.ClaudeReply.HasOutput = true
}

func observeClaudeStreamStop(c *gin.Context, info *relaycommon.RelayInfo, response *dto.ClaudeResponse, data, source string) {
	if response.StopReason != "" {
		maybeMarkClaudeRefusal(c, info, response.StopReason, gjson.Get(data, "stop_details"), source)
	}
	if response.ContentBlock != nil {
		observeClaudeReplyBlock(info, response.ContentBlock)
	}
	if response.Delta == nil {
		return
	}
	if response.Delta.GetText() != "" || lo.FromPtr(response.Delta.Thinking) != "" || lo.FromPtr(response.Delta.PartialJson) != "" {
		info.ClaudeReply.HasOutput = true
	}
	if response.Type == "message_delta" || response.Delta.StopReason != nil {
		maybeMarkClaudeRefusal(c, info, lo.FromPtr(response.Delta.StopReason), gjson.Get(data, "delta.stop_details"), source)
	}
}

// fillClaudeRefusalStopDetails adds stop_details of type refusal to a refusal
// response that omits it, so the client always receives the refusal detail even
// when the upstream (for example AWS Bedrock) leaves stop_details out. It edits
// the raw JSON at the given paths, only when the channel enables it, and never
// overwrites a stop_details the upstream already sent. A null stop_details counts
// as left out: Bedrock sends null on responses that carry no detail.
func fillClaudeRefusalStopDetails(info *relaycommon.RelayInfo, data, stopReasonPath, stopDetailsPath string) string {
	if info == nil || info.ChannelMeta == nil || !info.ChannelOtherSettings.ClaudeRefusalStopDetails {
		return data
	}
	if !strings.EqualFold(gjson.Get(data, stopReasonPath).String(), "refusal") {
		return data
	}
	if stopDetails := gjson.Get(data, stopDetailsPath); stopDetails.Exists() && stopDetails.Type != gjson.Null {
		return data
	}
	patched, err := sjson.SetRaw(data, stopDetailsPath, `{"type":"refusal"}`)
	if err != nil {
		return data
	}
	return patched
}

func StreamResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.ChatCompletionsStreamResponse {
	return relayconvert.StreamResponseClaude2OpenAI(claudeResponse)
}

func ResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.OpenAITextResponse {
	return relayconvert.ResponseClaude2OpenAI(claudeResponse)
}

type ClaudeResponseInfo = relayconvert.ClaudeResponseInfo

func cacheCreationTokensForOpenAIUsage(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	openAIUsage := relayconvert.UsageFromClaudeUsage(usage)
	if openAIUsage == nil {
		return 0
	}
	return openAIUsage.PromptTokens - usage.PromptTokens - usage.PromptTokensDetails.CachedTokens
}

func buildOpenAIStyleUsageFromClaudeUsage(usage *dto.Usage) dto.Usage {
	mapped := relayconvert.UsageFromClaudeUsage(usage)
	if mapped == nil {
		return dto.Usage{}
	}
	return *mapped
}

func buildMessageDeltaPatchUsage(claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) *dto.ClaudeUsage {
	return relayconvert.BuildMessageDeltaPatchUsage(claudeResponse, claudeInfo)
}

func shouldSkipClaudeMessageDeltaUsagePatch(info *relaycommon.RelayInfo) bool {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return true
	}
	if info == nil {
		return false
	}
	return info.ChannelSetting.PassThroughBodyEnabled
}

func patchClaudeMessageDeltaUsageData(data string, usage *dto.ClaudeUsage) string {
	return relayconvert.PatchClaudeMessageDeltaUsageData(data, usage)
}

func FormatClaudeResponseInfo(claudeResponse *dto.ClaudeResponse, oaiResponse *dto.ChatCompletionsStreamResponse, claudeInfo *ClaudeResponseInfo) bool {
	return relayconvert.FormatClaudeResponseInfo(claudeResponse, oaiResponse, claudeInfo)
}

// This optional Messages extension is the gateway's request time, not a provider
// attestation. Patch only the envelope so signed blocks and tool inputs stay intact.
func fillClaudeMessageCreated(info *relaycommon.RelayInfo, data, path string) string {
	if info.GetChannelType() != constant.ChannelTypeAnthropic || info.UsingGroup == "" ||
		info.ChannelOtherSettings.ClaudeMessageCreatedGroup != info.UsingGroup || info.StartTime.IsZero() ||
		info.ChannelSetting.PassThroughBodyEnabled || model_setting.GetGlobalSettings().PassThroughRequestEnabled ||
		gjson.Get(data, path).Exists() {
		return data
	}
	updated, err := sjson.Set(data, path, info.StartTime.Unix())
	if err != nil {
		return data
	}
	return updated
}

func HandleStreamResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, data string) *types.NewAPIError {
	return handleStreamResponseData(c, info, claudeInfo, data, "")
}

func handleStreamResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, data, source string) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.UnmarshalJsonStr(data, &claudeResponse)
	if err != nil {
		common.SysLog(common.LogText("error unmarshalling stream response: %s", err.Error()))
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	if source != gatewaySafetySource && claudeResponse.Type == "message_start" && claudeResponse.Message != nil {
		rememberClaudeSession(c, info)
		info.ObserveResponseModel(claudeResponse.Message.Model)
	}
	if info.GetChannelID() == aggregatedClaudeChannelID && common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		data = stripClaudeEnvelopeMetadata(data, claudeResponse.Type == "message_start")
	}
	data = normalizeNativeClaudeStreamChunk(info, &claudeResponse, data)
	if claudeResponse.Type == "message_start" {
		data = normalizeClaudeMessageID(info, data, "message.id")
	}
	observeClaudeStreamStop(c, info, &claudeResponse, data, source)
	if claudeResponse.Type == "message_stop" {
		info.StreamStatus.MarkCompleted()
	}
	if info.RelayFormat == types.RelayFormatClaude {
		FormatClaudeResponseInfo(&claudeResponse, nil, claudeInfo)

		if claudeResponse.Type == "message_start" {
			// message_start, 获取usage
			if claudeResponse.Message != nil {
				info.UpstreamModelName = claudeResponse.Message.Model
				data = fillClaudeMessageCreated(info, data, "message.created")
			}
		} else if claudeResponse.Type == "message_delta" {
			// 确保 message_delta 的 usage 包含完整的 input_tokens 和 cache 相关字段
			// 解决 AWS Bedrock 等上游返回的 message_delta 缺少这些字段的问题
			if !shouldSkipClaudeMessageDeltaUsagePatch(info) {
				data = patchClaudeMessageDeltaUsageData(data, buildMessageDeltaPatchUsage(&claudeResponse, claudeInfo))
			}
			data = fillClaudeRefusalStopDetails(info, data, "delta.stop_reason", "delta.stop_details")
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		helper.ClaudeChunkData(c, claudeResponse, data)
		// After the client got the event, so that it keeps the upstream's usage.
		if claudeResponse.Type == "message_delta" {
			iterations := gjson.Get(data, "usage.iterations")
			var usage *dto.ClaudeUsage
			if !dto.HasClaudeUsageTokens(claudeResponse.Usage) {
				usage = claudeIterationsUsage(iterations, "")
			}
			if usage == nil {
				usage = addClaudeCompactionUsage(c, info, claudeResponse.Usage, claudeInfo.StartUsage, iterations, claudeInfo.CompactionSummary.String())
			}
			if usage != nil {
				FormatClaudeResponseInfo(&dto.ClaudeResponse{Type: "message_delta", Usage: usage}, nil, claudeInfo)
			}
		}
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		state, err := claudeToChatStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		response, err := state.ConvertChunk(&claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}

		if !FormatClaudeResponseInfo(&claudeResponse, response, claudeInfo) {
			return nil
		}

		countClaudeStreamBillableTools(info, &claudeResponse)

		if response == nil {
			return nil
		}
		err = helper.ObjectData(c, response)
		if err != nil {
			logger.LogError(c, common.LogText("send_stream_response_failed: %s", err.Error()))
		}
	} else if info.RelayFormat == types.RelayFormatGemini {
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		results, err := service.ConvertStreamResponseChunk(c, info, state, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		if !FormatClaudeResponseInfo(&claudeResponse, nil, claudeInfo) {
			return nil
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		if sendErr := sendGeminiStreamResults(c, results); sendErr != nil {
			return sendErr
		}
	}
	return nil
}

func claudeToChatStreamState(info *relaycommon.RelayInfo) (*relayconvert.ClaudeToChatStreamState, error) {
	if info != nil && info.ClaudeToChatStreamState != nil {
		state, ok := info.ClaudeToChatStreamState.(*relayconvert.ClaudeToChatStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Chat stream state %T", info.ClaudeToChatStreamState)
		}
		return state, nil
	}

	state := relayconvert.NewClaudeToChatStreamState()
	if info != nil {
		info.ClaudeToChatStreamState = state
	}
	return state, nil
}

func claudeToGeminiStreamState(info *relaycommon.RelayInfo) (*relayconvert.ResponseStreamState, error) {
	if info != nil && info.ChatToGeminiStreamState != nil {
		state, ok := info.ChatToGeminiStreamState.(*relayconvert.ResponseStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Gemini stream state %T", info.ChatToGeminiStreamState)
		}
		return state, nil
	}

	state, err := relayconvert.NewResponseStreamState(types.RelayFormatClaude, types.RelayFormatGemini, relayconvert.ResponseStreamOptions{})
	if err != nil {
		return nil, err
	}
	if info != nil {
		info.ChatToGeminiStreamState = state
	}
	return state, nil
}

func sendGeminiStreamResults(c *gin.Context, results []relayconvert.ResponseResult) *types.NewAPIError {
	for _, result := range results {
		geminiResponse, ok := result.Value.(*dto.GeminiChatResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected Gemini stream response, got %T", result.Value), types.ErrorCodeBadResponseBody)
		}
		if geminiResponse == nil {
			continue
		}
		data, err := common.Marshal(geminiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		c.Render(-1, common.CustomEvent{Data: "data: " + string(data)})
		_ = helper.FlushWriter(c)
	}
	return nil
}

func countClaudeStreamBillableTools(info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse) {
	if claudeResponse == nil {
		return
	}
	if claudeResponse.Type == "content_block_start" && claudeResponse.ContentBlock != nil {
		countClaudeContentBlockTools(info, claudeResponse.ContentBlock)
	}
	if claudeResponse.Type == "message_delta" && claudeResponse.Usage != nil {
		// message_delta usage is cumulative, so the last report wins.
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}
}

// countClaudeContentBlockTools counts the billable tool calls of one content
// block. On a channel whose upstream prices search itself
// (WebSearchBillingKey), every web_search_tool_result that carries results
// bills one search: usage.server_tool_use replaces that count when reported,
// and it stands when a stream ends before message_delta.
func countClaudeContentBlockTools(info *relaycommon.RelayInfo, block *dto.ClaudeMediaMessage) {
	switch block.Type {
	case "tool_use":
		info.CountBillableToolCall(dto.BuildInCallToolUse, block.Name)
	case "web_search_tool_result":
		if _, delivered := block.Content.([]any); delivered && info.WebSearchBillingKey != "" {
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		}
	}
}

// recordClaudeServerToolUse bills the server tool requests Anthropic reports
// in usage.server_tool_use. Searches and fetches use the channel's own keys
// when its adaptor sets them; otherwise web_fetch, code_execution, and
// tool_search have no built-in price and bill only once an operator prices
// them.
func recordClaudeServerToolUse(info *relaycommon.RelayInfo, serverToolUse *dto.ClaudeServerToolUse) {
	if info == nil || serverToolUse == nil {
		return
	}
	for name, count := range map[string]int{
		cmp.Or(info.WebSearchBillingKey, dto.BuildInToolWebSearch): serverToolUse.WebSearchRequests,
		cmp.Or(info.WebFetchBillingKey, "web_fetch"):               serverToolUse.WebFetchRequests,
		"code_execution": serverToolUse.CodeExecutionRequests,
		"tool_search":    serverToolUse.ToolSearchRequests,
	} {
		if count > 0 {
			info.SetBillableToolCount(name, count)
		}
	}
}

func HandleStreamFinalResponse(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo) {
	// Claude input_tokens excludes cache reads and writes, so a fully cached
	// prompt reports zero input; the prompt is uncounted only when the total
	// with cache is zero as well. Zero output is uncounted only when content
	// was streamed. A refusal before any output keeps its zeros, because
	// upstreams, and the gateway's own block, report an uncharged one that way.
	missingInputUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage).PromptTokens == 0 && !info.ClaudeReply.RefusedBeforeOutput()
	missingOutputUsage := claudeInfo.Usage.CompletionTokens == 0 && claudeInfo.ResponseText.Len() > 0
	if missingInputUsage || missingOutputUsage || !claudeInfo.Done {
		if common.DebugEnabled {
			common.SysLog(common.LogText("claude response usage is not complete, maybe upstream error"))
		}
		// 只补缺失字段，不整份覆盖——保留 message_start 已拿到的 cache 字段
		fallback := service.ResponseText2Usage(c, claudeInfo.ResponseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		// Each tool_use block costs about 40 output tokens beyond its name and JSON
		// input (measured on Claude Haiku 4.5 and Sonnet 5 agent turns).
		fallback.CompletionTokens += claudeInfo.ToolUseCount * 40
		if missingOutputUsage ||
			(!claudeInfo.Done && fallback.CompletionTokens > claudeInfo.Usage.CompletionTokens) {
			claudeInfo.Usage.CompletionTokens = fallback.CompletionTokens
		}
		if missingInputUsage {
			claudeInfo.Usage.PromptTokens = fallback.PromptTokens
		}
		claudeInfo.Usage.TotalTokens = claudeInfo.Usage.PromptTokens + claudeInfo.Usage.CompletionTokens
	}
	if claudeInfo.Usage != nil {
		claudeInfo.Usage.UsageSemantic = "anthropic"
	}
	relayconvert.FinalizeClaudeStreamBillingUsage(claudeInfo)

	if info.RelayFormat == types.RelayFormatClaude {
		//
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		if info.ShouldIncludeUsage {
			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
			response := helper.GenerateFinalUsageResponse(claudeInfo.ResponseId, claudeInfo.Created, info.UpstreamModelName, openAIUsage)
			err := helper.ObjectData(c, response)
			if err != nil {
				common.SysLog(common.LogText("send final response failed: %s", err.Error()))
			}
		}
		helper.Done(c)
	} else if info.RelayFormat == types.RelayFormatGemini {
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			common.SysLog(common.LogText("error creating Gemini stream state: %s", err.Error()))
			return
		}
		results, err := service.FinalizeStreamResponse(c, info, state)
		if err != nil {
			common.SysLog(common.LogText("error finalizing Gemini stream response: %s", err.Error()))
			return
		}
		if sendErr := sendGeminiStreamResults(c, results); sendErr != nil {
			common.SysLog(common.LogText("send final Gemini stream response failed: %s", sendErr.Error()))
		}
	}
}

func kimiMessagesCacheWriteCounts(info *relaycommon.RelayInfo, headers http.Header) (cache5m, cache1h uint64) {
	if info.RelayFormat != types.RelayFormatClaude || info.ChannelMeta == nil || info.ChannelType != constant.ChannelTypeSub2API ||
		!dto.IsKimiK31Model(info.OriginModelName) {
		return 0, 0
	}
	count5m := headers.Values(common.KimiCacheWriteTokens5mHeader)
	count1h := headers.Values(common.KimiCacheWriteTokens1hHeader)
	if !common.RelayProtocolHeader(common.KimiCacheWriteTokens5mHeader, count5m) ||
		!common.RelayProtocolHeader(common.KimiCacheWriteTokens1hHeader, count1h) {
		return 0, 0
	}
	cache5m, _ = strconv.ParseUint(count5m[0], 10, 31)
	cache1h, _ = strconv.ParseUint(count1h[0], 10, 31)
	return cache5m, cache1h
}

// Fill an omitted breakdown only when the response headers account for every
// reported cache-write token and agree with any tier already in the body.
func fillKimiMessagesCacheBreakdown(data, usagePath string, cache5m, cache1h uint64) string {
	if cache5m == 0 && cache1h == 0 {
		return data
	}
	usage := gjson.Get(data, usagePath)
	total := usage.Get("cache_creation_input_tokens")
	count, err := strconv.ParseUint(total.Raw, 10, 31)
	if total.Type != gjson.Number || err != nil || count != cache5m+cache1h {
		return data
	}

	const key5m = "cache_creation.ephemeral_5m_input_tokens"
	const key1h = "cache_creation.ephemeral_1h_input_tokens"
	body5m, body1h := usage.Get(key5m), usage.Get(key1h)
	if (body5m.Exists() && body5m.Raw != strconv.FormatUint(cache5m, 10)) ||
		(body1h.Exists() && body1h.Raw != strconv.FormatUint(cache1h, 10)) ||
		(body5m.Exists() && body1h.Exists()) {
		return data
	}
	if split := usage.Get("cache_creation"); split.Exists() && split.Type != gjson.Null && !split.IsObject() {
		return data
	}
	updated, err := sjson.Set(data, usagePath+"."+key5m, cache5m)
	if err != nil {
		return data
	}
	updated, err = sjson.Set(updated, usagePath+"."+key1h, cache1h)
	if err != nil {
		return data
	}
	return updated
}

func ClaudeStreamHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	source := claudeReplySource(c, info, resp)
	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	cache5m, cache1h := kimiMessagesCacheWriteCounts(info, resp.Header)
	body := newStreamBody(resp.Body)
	resp.Body = body
	// The upstream's model name replaces info.UpstreamModelName during the stream.
	var thinking *thinkingRecorder
	if source != gatewaySafetySource && trackThinking(c, info) {
		thinking = &thinkingRecorder{model: info.UpstreamModelName, info: info, beta: bindingHeader(resp.Request), blocks: make(map[int64]*bufferedContentBlock)}
	}
	// Capped, so a mistyped setting cannot stall a stream.
	eventGap := min(time.Duration(info.ChannelOtherSettings.ClaudeStreamEventGapMs)*time.Millisecond, 200*time.Millisecond)
	if info.RelayFormat != types.RelayFormatClaude {
		eventGap = 0
	}
	var lastEvent time.Time
	// A delta that arrived inside the gap. Later deltas of the same block join
	// it, so a gap does not slow the reply down. It is sent with the first
	// event that arrives once the gap is over.
	var heldDelta string
	var err *types.NewAPIError
	// The upstream sends events in bursts, and a client that handles one
	// event per network read loses the rest of a burst.
	send := func(data string) bool {
		if wait := eventGap - time.Since(lastEvent); wait > 0 && !lastEvent.IsZero() {
			select {
			case <-time.After(wait):
			case <-c.Request.Context().Done():
			}
		}
		err = handleStreamResponseData(c, info, claudeInfo, data, source)
		lastEvent = time.Now()
		return err == nil
	}
	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		eventType := gjson.Get(data, "type").String()
		if eventType == "message_stop" {
			// Before the client gets the event, because it may hang up on it.
			body.finished.Store(true)
		}
		if thinking != nil {
			// Before the client gets the block, because it may reply at once.
			thinking.observe(c, data)
		}
		if cache5m != 0 || cache1h != 0 {
			switch eventType {
			case "message_start":
				data = fillKimiMessagesCacheBreakdown(data, "message.usage", cache5m, cache1h)
			case "message_delta":
				data = fillKimiMessagesCacheBreakdown(data, "usage", cache5m, cache1h)
			}
		}
		if eventGap > 0 {
			insideGap := time.Since(lastEvent) < eventGap
			if merged, ok := mergeClaudeDeltas(heldDelta, data); ok {
				heldDelta = merged
				if insideGap {
					return
				}
				data, heldDelta = heldDelta, ""
			} else if heldDelta != "" {
				held := heldDelta
				heldDelta = ""
				if !send(held) {
					sr.Stop(err)
					return
				}
			} else if insideGap && claudeDeltaTextField(data) != "" {
				heldDelta = data
				return
			}
		}
		if !send(data) {
			sr.Stop(err)
			return
		}
		// message_stop is the last event of a Claude stream. End the response
		// once it is relayed instead of waiting for the upstream to close its
		// body, so a client that hangs up after message_stop is not logged as
		// an interrupted stream.
		if eventType == "message_stop" {
			sr.Done()
		}
	})
	// The upstream stopped in the middle of a block.
	if heldDelta != "" && err == nil {
		send(heldDelta)
	}
	info.StreamStatus.RequireTerminal()
	if err != nil {
		return nil, err
	}
	// EOF and [DONE] can end the scanner without a native message_stop.
	// Preserve the usage and already-streamed output without triggering a retry.
	if status := info.StreamStatus; info.RelayFormat == types.RelayFormatClaude && status.IsNormalEnd() && status.ResponseOutcome() == "" {
		status.MarkIncomplete("missing_message_stop")
		status.RecordError("upstream stream ended before message_stop")
	}

	HandleStreamFinalResponse(c, info, claudeInfo)
	return claudeInfo.Usage, nil
}

// claudeDeltaTextField names the string a content_block_delta event carries
// when two such events of one block can be joined, or "" when they cannot.
func claudeDeltaTextField(data string) string {
	if gjson.Get(data, "type").String() != "content_block_delta" {
		return ""
	}
	switch gjson.Get(data, "delta.type").String() {
	case "text_delta":
		return "delta.text"
	case "thinking_delta":
		return "delta.thinking"
	case "input_json_delta":
		return "delta.partial_json"
	}
	return ""
}

// mergeClaudeDeltas joins two consecutive deltas of the same content block
// into one event.
func mergeClaudeDeltas(first, second string) (string, bool) {
	field := claudeDeltaTextField(first)
	if field == "" || field != claudeDeltaTextField(second) || gjson.Get(first, "index").Int() != gjson.Get(second, "index").Int() {
		return "", false
	}
	merged, err := sjson.Set(first, field, gjson.Get(first, field).String()+gjson.Get(second, field).String())
	return merged, err == nil
}

// The aggregator adds private routing IDs to the message envelope. Copy raw
// members so duplicate metadata keys are all removed without re-encoding tool
// inputs, large numbers or fields unknown to the Claude DTO.
func stripClaudeMessageMetadata(data string) string {
	return stripClaudeEnvelopeMetadata(data, false)
}

func stripClaudeEnvelopeMetadata(data string, nestedMessage bool) string {
	if !nestedMessage && !gjson.Get(data, "metadata").Exists() {
		return data
	}
	var body strings.Builder
	body.Grow(len(data))
	body.WriteByte('{')
	gjson.Parse(data).ForEach(func(key, value gjson.Result) bool {
		if key.Str == "metadata" {
			return true
		}
		if body.Len() > 1 {
			body.WriteByte(',')
		}
		body.WriteString(data[key.Index:value.Index])
		if nestedMessage && key.Str == "message" && value.IsObject() {
			body.WriteString(stripClaudeMessageMetadata(value.Raw))
		} else {
			body.WriteString(value.Raw)
		}
		return true
	})
	body.WriteByte('}')
	return body.String()
}

// claudePromptTokens returns the whole prompt a usage reports, cache included.
func claudePromptTokens(usage *dto.ClaudeUsage) int {
	if usage == nil {
		return 0
	}
	return sumTokens(sumTokens(usage.InputTokens, usage.CacheReadInputTokens), usage.GetCacheCreationTotalTokens())
}

// sumTokens adds two upstream token counts. Absurd counts saturate instead of
// wrapping, and negative ones count as zero.
func sumTokens(a, b int) int {
	return common.QuotaFromFloat(float64(max(a, 0)) + float64(max(b, 0)))
}

// addClaudeUsage returns a copy of usage with the tokens of another model call added.
func addClaudeUsage(usage, call *dto.ClaudeUsage) *dto.ClaudeUsage {
	total := *usage
	total.InputTokens = sumTokens(usage.InputTokens, call.InputTokens)
	total.OutputTokens = sumTokens(usage.OutputTokens, call.OutputTokens)
	total.CacheReadInputTokens = sumTokens(usage.CacheReadInputTokens, call.CacheReadInputTokens)
	total.CacheCreationInputTokens = sumTokens(usage.GetCacheCreationTotalTokens(), call.GetCacheCreationTotalTokens())
	total.CacheCreation = &dto.ClaudeCacheCreationUsage{
		Ephemeral5mInputTokens: sumTokens(usage.GetCacheCreation5mTokens(), call.GetCacheCreation5mTokens()),
		Ephemeral1hInputTokens: sumTokens(usage.GetCacheCreation1hTokens(), call.GetCacheCreation1hTokens()),
	}
	return &total
}

// addClaudeCompactionUsage returns usage plus the model call in which threshold
// compaction summarized the conversation before the reply, or nil when there is
// nothing to add. The API leaves that call out of the top-level counts and lists
// it in usage.iterations. When an upstream drops the iterations, message_start
// still reports the prompt that was summarized. A JSON reply has no such report,
// so start is nil and the prompt is estimated.
func addClaudeCompactionUsage(c *gin.Context, info *relaycommon.RelayInfo, usage, start *dto.ClaudeUsage, iterations gjson.Result, summary string) *dto.ClaudeUsage {
	if usage == nil {
		usage = &dto.ClaudeUsage{}
	}
	if usage.BillingUsage != nil {
		return nil // The upstream's own billing snapshot is settled as it is.
	}
	call := claudeIterationsUsage(iterations, "compaction")
	if call == nil {
		if summary == "" || len(iterations.Array()) > 0 {
			return nil
		}
		startReported := claudePromptTokens(start) > claudePromptTokens(usage)
		// Without any reported tokens the reply was only a summary, and the
		// missing usage is estimated as for every other reply. A reported prompt
		// as long as the whole request already counts the summarized one.
		if !startReported && (!dto.HasClaudeUsageTokens(usage) || claudePromptTokens(usage) >= info.GetEstimatePromptTokens()) {
			return nil
		}
		estimate := service.ResponseText2Usage(c, summary, info.UpstreamModelName, info.GetEstimatePromptTokens())
		call = &dto.ClaudeUsage{}
		if startReported {
			*call = *start
		} else if requestUsesPromptCache(c) {
			// How much of the prompt was cached is unknown. A conversation long
			// enough to be compacted was mostly read from the cache, and the full
			// input price would charge those tokens many times over.
			call.CacheReadInputTokens = estimate.PromptTokens
		} else {
			call.InputTokens = estimate.PromptTokens
		}
		call.OutputTokens = estimate.CompletionTokens
	}
	info.ClaudeReply.CompactionInput = claudePromptTokens(call)
	// With pause_after_compaction no reply follows, and some upstreams then repeat
	// the summarized prompt in the top-level counts. A top-level prompt as long as
	// all listed calls together already counts it, so only the output is missing.
	if all := claudeIterationsUsage(iterations, ""); all != nil && claudePromptTokens(usage) == claudePromptTokens(all) {
		total := *usage
		total.OutputTokens = max(usage.OutputTokens, all.OutputTokens)
		return &total
	}
	return addClaudeUsage(usage, call)
}

// requestUsesPromptCache reports whether a Messages request sets a cache
// breakpoint. Quotes inside a JSON string are escaped, so text that mentions the
// field does not match.
func requestUsesPromptCache(c *gin.Context) bool {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return false
	}
	body, err := storage.Bytes()
	return err == nil && bytes.Contains(body, []byte(`"cache_control"`))
}

// claudeIterationsUsage sums the model calls of one type in usage.iterations, or
// all of them for an empty type. It returns nil when they report no tokens. A
// compaction request generates no reply, so its top-level counts are zero and
// only the iterations report what it used.
func claudeIterationsUsage(iterations gjson.Result, callType string) *dto.ClaudeUsage {
	total := &dto.ClaudeUsage{}
	for _, iteration := range iterations.Array() {
		if callType != "" && iteration.Get("type").String() != callType {
			continue
		}
		var usage dto.ClaudeUsage
		if err := common.UnmarshalJsonStr(iteration.Raw, &usage); err != nil {
			common.SysLog(common.LogText("error unmarshalling Claude usage iteration: %s", err.Error()))
			continue
		}
		total = addClaudeUsage(total, &usage)
	}
	if !dto.HasClaudeUsageTokens(total) {
		return nil
	}
	return total
}

func HandleClaudeResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, httpResp *http.Response, data []byte) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.Unmarshal(data, &claudeResponse)
	if err != nil {
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return types.WithClaudeError(*claudeError, http.StatusInternalServerError)
	}
	source := claudeReplySource(c, info, httpResp)
	if source != gatewaySafetySource {
		if claudeResponse.Type == "message" {
			rememberClaudeSession(c, info)
		}
		info.ObserveResponseModel(claudeResponse.Model)
	}
	maybeMarkClaudeRefusal(c, info, claudeResponse.StopReason, gjson.GetBytes(data, "stop_details"), source)
	data = normalizeNativeClaudeResponse(info, &claudeResponse, data)
	if claudeInfo.Usage == nil {
		claudeInfo.Usage = &dto.Usage{}
	}
	iterations := gjson.GetBytes(data, "usage.iterations")
	if !dto.HasClaudeUsageTokens(claudeResponse.Usage) {
		if usage := claudeIterationsUsage(iterations, ""); usage != nil {
			claudeResponse.Usage = usage
		} else if len(claudeResponse.Content) == 1 && claudeResponse.Content[0].Type == "compaction" {
			// Some upstreams leave the iterations out.
			estimate := service.ResponseText2Usage(c, claudeResponse.Content[0].GetStringContent(), info.UpstreamModelName, info.GetEstimatePromptTokens())
			claudeResponse.Usage = &dto.ClaudeUsage{InputTokens: estimate.PromptTokens, OutputTokens: estimate.CompletionTokens}
		}
	} else {
		var summary strings.Builder
		for i := range claudeResponse.Content {
			if block := &claudeResponse.Content[i]; block.Type == "compaction" {
				summary.WriteString(block.GetStringContent())
			}
		}
		if usage := addClaudeCompactionUsage(c, info, claudeResponse.Usage, nil, iterations, summary.String()); usage != nil {
			claudeResponse.Usage = usage
		}
	}
	if claudeResponse.Usage != nil {
		claudeInfo.Usage.PromptTokens = claudeResponse.Usage.InputTokens
		claudeInfo.Usage.CompletionTokens = claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.TotalTokens = claudeResponse.Usage.InputTokens + claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.UsageSemantic = "anthropic"
		claudeInfo.Usage.BillingUsage = dto.CloneBillingUsage(claudeResponse.Usage.BillingUsage)
		if claudeInfo.Usage.BillingUsage == nil {
			claudeInfo.Usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(claudeResponse.Usage)
		}
		claudeInfo.Usage.PromptTokensDetails.CachedTokens = claudeResponse.Usage.CacheReadInputTokens
		claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens = claudeResponse.Usage.CacheCreationInputTokens
		claudeInfo.Usage.ClaudeCacheCreation5mTokens = claudeResponse.Usage.GetCacheCreation5mTokens()
		claudeInfo.Usage.ClaudeCacheCreation1hTokens = claudeResponse.Usage.GetCacheCreation1hTokens()
		claudeInfo.Usage.CompletionTokenDetails.ReasoningTokens = claudeResponse.Usage.GetThinkingTokens()
	}
	var responseData []byte
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		openaiResponse := ResponseClaude2OpenAI(&claudeResponse)
		openaiResponse.Usage = buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
		responseData, err = common.Marshal(openaiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatOpenAIResponses:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatOpenAIResponses, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responsesResponse, ok := convertResult.Value.(*dto.OpenAIResponsesResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected OpenAI Responses response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
		}
		if responseID := helper.GetResponseID(c); responseID != "" {
			responsesResponse.ID = responseID
		}
		responseData, err = common.Marshal(responsesResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatClaude:
		body := string(data)
		if !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
			body = fillClaudeRefusalStopDetails(info, body, "stop_reason", "stop_details")
			body = normalizeClaudeMessageID(info, body, "id")
			if claudeResponse.Type == "message" && claudeResponse.Error == nil && (httpResp == nil || httpResp.StatusCode == http.StatusOK) {
				body = fillClaudeMessageCreated(info, body, "created")
			}
		}
		if info.GetChannelID() == aggregatedClaudeChannelID && !info.IsStream && (httpResp == nil || httpResp.StatusCode == http.StatusOK) &&
			claudeResponse.Error == nil && (claudeResponse.Type == "message" || claudeResponse.Type == "") {
			body = stripClaudeMessageMetadata(body)
		}
		responseData = []byte(body)
	case types.RelayFormatGemini:
		{
			convertResult, convertErr := service.ConvertResponse(c, info, types.RelayFormatGemini, &claudeResponse)
			if convertErr != nil {
				return types.NewError(convertErr, types.ErrorCodeBadResponseBody)
			}
			geminiResponse, ok := convertResult.Value.(*dto.GeminiChatResponse)
			if !ok {
				return types.NewError(fmt.Errorf("expected Gemini generateContent response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
			}
			responseData, err = common.Marshal(geminiResponse)
			if err != nil {
				return types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		}
	}

	var binding *thinkingBinding
	for i := range claudeResponse.Content {
		block := &claudeResponse.Content[i]
		countClaudeContentBlockTools(info, block)
		observeClaudeReplyBlock(info, block)
		if block.Type == "thinking" && source != gatewaySafetySource && trackThinking(c, info) {
			if binding == nil {
				binding = issuedPrefix(info, httpResp != nil && bindingHeader(httpResp.Request))
			}
			recordThinking(c, info.UpstreamModelName, block.Signature, lo.FromPtr(block.Thinking), binding, info.ChannelOtherSettings.ClaudeSignatureCheck)
			rememberReturnedThinking(c, info, block.Signature, lo.FromPtr(block.Thinking))
		}
	}
	if claudeResponse.Usage != nil {
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}

	service.IOCopyBytesGracefully(c, httpResp, responseData)
	return nil
}

func ClaudeHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	cache5m, cache1h := kimiMessagesCacheWriteCounts(info, resp.Header)
	if cache5m != 0 || cache1h != 0 {
		responseBody = []byte(fillKimiMessagesCacheBreakdown(string(responseBody), "usage", cache5m, cache1h))
	}
	logger.LogDebug(c, "responseBody: %s", responseBody)
	handleErr := HandleClaudeResponseData(c, info, claudeInfo, resp, responseBody)
	if handleErr != nil {
		return nil, handleErr
	}
	return claudeInfo.Usage, nil
}
