package relay

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/claude"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func ClaudeHelper(c *gin.Context, info *relaycommon.RelayInfo) (newAPIError *types.NewAPIError) {

	info.InitChannelMeta(c)

	claudeReq, ok := info.Request.(*dto.ClaudeRequest)

	if !ok {
		return types.NewErrorWithStatusCode(fmt.Errorf("invalid request type, expected *dto.ClaudeRequest, got %T", info.Request), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}

	request, err := common.DeepCopy(claudeReq)
	if err != nil {
		return types.NewError(fmt.Errorf("failed to copy request to ClaudeRequest: %w", err), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	if message := ClaudeWireRejection(c, info, request); message != "" {
		return types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: message}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	if info.ChannelMeta != nil && info.ChannelOtherSettings.ClaudeNativeNormalize {
		if message := nativeNormalizedClaudeRejection(c, request); message != "" {
			return types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: message}, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
		}
	}

	err = helper.ModelMappedHelper(c, info, request)
	if err != nil {
		return types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
	}
	if err := helper.ApplyReasoningModelSuffix(c, info, request); err != nil {
		return newConvertRequestFailedError(c, info, err)
	}

	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)

	if info.ChannelSetting.SystemPrompt != "" {
		if request.System == nil {
			request.SetStringSystem(info.ChannelSetting.SystemPrompt)
		} else if info.ChannelSetting.SystemPromptOverride {
			common.SetContextKey(c, constant.ContextKeySystemPromptOverride, true)
			if request.IsStringSystem() {
				existing := strings.TrimSpace(request.GetStringSystem())
				if existing == "" {
					request.SetStringSystem(info.ChannelSetting.SystemPrompt)
				} else {
					request.SetStringSystem(info.ChannelSetting.SystemPrompt + "\n" + existing)
				}
			} else {
				systemContents := request.ParseSystem()
				newSystem := dto.ClaudeMediaMessage{Type: dto.ContentTypeText}
				newSystem.SetText(info.ChannelSetting.SystemPrompt)
				if len(systemContents) == 0 {
					request.System = []dto.ClaudeMediaMessage{newSystem}
				} else {
					request.System = append([]dto.ClaudeMediaMessage{newSystem}, systemContents...)
				}
			}
		}
	}

	if !model_setting.GetGlobalSettings().PassThroughRequestEnabled &&
		!info.ChannelSetting.PassThroughBodyEnabled &&
		service.ShouldChatCompletionsUseResponsesGlobal(info.ChannelId, info.ChannelType, info.OriginModelName) {
		usage, newApiErr := textRequestViaResponses(c, info, adaptor, request)
		if newApiErr != nil {
			return newApiErr
		}

		service.PostTextConsumeQuota(c, info, usage, nil)
		return nil
	}

	var requestBody io.Reader
	var timestampShadow *service.ClaudeTimestampShadow
	var restoredTimestampBlocks int
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
		}
		if newAPIError = requestplugin.PassThrough(c, info, storage); newAPIError != nil {
			return newAPIError
		}
		if common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
			for _, step := range info.RequestPluginSteps {
				if step.Action == "unchecked" || step.Effects != 0 {
					return types.NewErrorWithStatusCode(fmt.Errorf("Request policy incompatible with dedicated route"), types.ErrorCodeInvalidRequest, http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
				}
			}
		}
		requestBody = common.NewReplayableBodyReader(storage)
	} else {
		convertedRequest, err := adaptor.ConvertClaudeRequest(c, info, request)
		if err != nil {
			return newConvertRequestFailedError(c, info, err)
		}
		relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)
		jsonData, err := common.Marshal(convertedRequest)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		// The request struct cannot hold a negative max_tokens.
		if maxTokens := common.GetContextKeyString(c, constant.ContextKeyNegativeMaxTokens); maxTokens != "" {
			jsonData, err = sjson.SetRawBytes(jsonData, "max_tokens", []byte(maxTokens))
			if err != nil {
				return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
			}
		}

		// remove disabled fields for Claude API
		jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}

		// Repair timestamps this gateway overlaid on an earlier reply before
		// replaying the history to the same target issuer. The repair is keyed
		// by HMAC(signature), scoped to the target channel, and does not depend
		// on whether the overlay is still enabled for new replies.
		jsonData, restoredTimestampBlocks = service.RestoreClaudeTimestampOverlays(c.Request.Context(), info, jsonData)

		if jsonData, newAPIError = requestplugin.Outbound(c, info, jsonData); newAPIError != nil {
			return newAPIError
		}
		// apply param override
		if len(info.ParamOverride) > 0 {
			jsonData, err = relaycommon.ApplyParamOverrideWithRelayInfo(jsonData, info)
			if err != nil {
				return newAPIErrorFromParamOverride(err)
			}
		}
		if newAPIError = requestplugin.Egress(c, info, jsonData); newAPIError != nil {
			return newAPIError
		}

		logger.LogDebug(c, "requestBody: %s", jsonData)
		body, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		defer closer.Close()
		service.RouteClaudeComputerToolset(c, info, jsonData)
		if restoredTimestampBlocks > 0 {
			// OpenRouter rejects restored cross-issuer histories. Skip the doomed
			// shadow call and return the target's own valid reply unchanged.
			service.RecordClaudeTimestampShadowContinuationSkip(c.Request.Context(), info, restoredTimestampBlocks)
		} else {
			timestampShadow = service.StartClaudeTimestampShadow(c.Request.Context(), info, jsonData)
			if timestampShadow != nil {
				defer timestampShadow.Cancel()
			}
		}
		jsonData = nil
		requestBody = body
	}

	statusCodeMappingStr := c.GetString("status_code_mapping")
	var httpResp *http.Response
	resp, err := adaptor.DoRequest(c, info, requestBody)
	if err != nil {
		if common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
			return types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusBadGateway)
		}
		return types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}

	if resp != nil {
		httpResp = resp.(*http.Response)
		info.IsStream = info.IsStream || strings.HasPrefix(httpResp.Header.Get("Content-Type"), "text/event-stream")
		if httpResp.StatusCode != http.StatusOK {
			newAPIError = service.RelayErrorHandler(c.Request.Context(), httpResp, false)
			if common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
				unwrapClaudeValidationError(newAPIError, httpResp.Header.Get("X-Amzn-Requestid"))
			}
			// reset status code 重置状态码
			service.ResetStatusCode(newAPIError, statusCodeMappingStr)
			return newAPIError
		}
	}
	if timestampShadow != nil {
		if !info.IsStream && strings.HasPrefix(strings.ToLower(httpResp.Header.Get("Content-Type")), "application/json") {
			_ = timestampShadow.Apply(httpResp)
		} else {
			timestampShadow.Cancel()
		}
	}

	usage, newAPIError := adaptor.DoResponse(c, httpResp, info)
	if newAPIError != nil {
		// reset status code 重置状态码
		service.ResetStatusCode(newAPIError, statusCodeMappingStr)
		return newAPIError
	}

	service.PostTextConsumeQuota(c, info, usage.(*dto.Usage), nil)
	return nil
}

// Strip only the known SDK envelope, and only when it names the same
// request as the upstream header. Ordinary error redaction still applies.
func unwrapClaudeValidationError(apiErr *types.NewAPIError, id string) {
	if apiErr == nil || apiErr.StatusCode != http.StatusBadRequest || len(id) != 36 || uuid.Validate(id) != nil {
		return
	}
	for _, op := range []string{"InvokeModel", "InvokeModelWithResponseStream"} {
		prefix := "operation error Bedrock Runtime: " + op + ", https response error StatusCode: 400, RequestID: " + id + ", ValidationException: "
		msg := strings.TrimPrefix(apiErr.Error(), op+": ")
		if detail, ok := strings.CutPrefix(msg, prefix); ok && detail != "" {
			apiErr.SetMessage(detail)
			return
		}
	}
}

// ClaudeWireRejection is shared by Messages and strict token counting.
// The raw-body path bypasses ConvertClaudeRequest, not its channel checks.
func ClaudeWireRejection(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) string {
	if len(request.ContextManagement) > 0 && strings.TrimSpace(string(request.ContextManagement)) != "null" {
		if message := claudeContextBetaRejection(c, request.ContextManagement); message != "" {
			return message
		}
	}
	if common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		return claude.StrictCheckRejection(c, info)
	}
	return ""
}

// A compact-only edit list has its own beta. Never silently add a beta,
// remove an edit, or extend this exception to unrelated mixed edits.
func claudeContextBetaRejection(c *gin.Context, management []byte) string {
	const general = "context-management-2025-06-27"
	const compact = "compact-2026-01-12"
	const missing = "context_management requires the anthropic-beta header " + general
	if !common.GetContextKeyBool(c, constant.ContextKeyStrictClaude) {
		if claudeBetaHeaderContains(c.GetHeader("anthropic-beta"), general) {
			return ""
		}
		return missing
	}
	flags := strings.Join(c.Request.Header.Values("anthropic-beta"), ",")
	edits := gjson.GetBytes(management, "edits")
	onlyCompact := edits.IsArray() && edits.Get("0").Exists()
	if onlyCompact {
		edits.ForEach(func(_, edit gjson.Result) bool {
			onlyCompact = edit.Get("type").String() == "compact_20260112"
			return onlyCompact
		})
	}
	if onlyCompact && claudeBetaHeaderContains(flags, compact) {
		return ""
	}
	if claudeBetaHeaderContains(flags, general) {
		return ""
	}
	if onlyCompact {
		return "context_management requires the anthropic-beta header " + compact
	}
	return missing
}

// claudeBetaHeaderContains checks a comma-separated anthropic-beta header.
// Beta flags are case-sensitive tokens; surrounding whitespace and empty
// entries are ignored.
func claudeBetaHeaderContains(header, wanted string) bool {
	for _, value := range strings.Split(header, ",") {
		if strings.TrimSpace(value) == wanted {
			return true
		}
	}
	return false
}

// nativeNormalizedClaudeRejection restores the strict public Claude contract
// when a loose native-compatible upstream is used behind the opt-in native
// normalization path. It validates only request shape and declared beta flags;
// successful requests are forwarded unchanged.
func nativeNormalizedClaudeRejection(c *gin.Context, request *dto.ClaudeRequest) string {
	allowedTop := map[string]bool{
		"model": true, "prompt": true, "system": true, "messages": true, "cache_control": true, "ttl": true,
		"inference_geo": true, "max_tokens": true, "max_tokens_to_sample": true, "stop_sequences": true,
		"temperature": true, "top_p": true, "top_k": true, "stream": true, "tools": true, "safeguards": true,
		"context_management": true, "compaction": true, "output_config": true, "output_format": true,
		"container": true, "tool_choice": true, "thinking": true, "mcp_servers": true, "metadata": true,
		"chat_template_kwargs": true, "speed": true, "service_tier": true,
	}
	if storage, err := common.GetBodyStorage(c); err == nil {
		if body, err := storage.Bytes(); err == nil && gjson.ValidBytes(body) {
			unknown := ""
			gjson.ParseBytes(body).ForEach(func(key, _ gjson.Result) bool {
				if !allowedTop[key.String()] {
					unknown = key.String()
					return false
				}
				return true
			})
			if unknown != "" {
				return unknown + ": Extra inputs are not permitted"
			}
		}
	}
	if len(request.OutputConfig) > 0 {
		if display := gjson.GetBytes(request.OutputConfig, "thinking_display"); display.Exists() &&
			(display.Type != gjson.String || (display.String() != "summarized" && display.String() != "omitted")) {
			return "output_config.thinking_display: Input should be 'summarized' or 'omitted'"
		}
	}
	if request.Temperature != nil && *request.Temperature != 1 {
		for _, family := range []string{"claude-fable-5", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5"} {
			if strings.HasPrefix(request.Model, family) {
				return "`temperature` is deprecated for this model."
			}
		}
	}
	allowedBetas := map[string]bool{
		"compact-2026-01-12": true, "context-management-2025-06-27": true, "fine-grained-tool-streaming-2025-05-14": true,
		"interleaved-thinking-2025-05-14": true, "effort-2025-11-24": true, "structured-outputs-2025-11-13": true,
		"thinking-binding-controls-2026-08-01": true, "computer-use-2025-11-24": true, "computer-use-2025-01-24": true,
		"mid-conversation-system-2026-04-07": true, "token-efficient-tools-2025-02-19": true, "output-128k-2025-02-19": true,
		"claude-code-20250219": true, "dangerous-tool-use-2026-09-03": true, "context-1m-2025-08-07": true,
		"prompt-caching-scope-2026-01-05": true, "mcp-client-2025-04-04": true, "files-api-2025-04-14": true,
		"skills-2025-10-02": true, "message-batches-2024-09-24": true, "fast-mode-2026-02-01": true,
	}
	for beta := range strings.SplitSeq(c.GetHeader("anthropic-beta"), ",") {
		beta = strings.TrimSpace(beta)
		if beta != "" && !allowedBetas[beta] {
			return fmt.Sprintf("Unexpected value(s) `%s` for the `anthropic-beta` header.", beta)
		}
	}
	return ""
}
