package service

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// DecideRelayRetry is the single retry decision for relay attempts. The reason
// is recorded in the request policy decision events of the log details.
func DecideRelayRetry(c *gin.Context, err *types.NewAPIError, retryTimes int) PolicyDecision {
	if err == nil {
		return PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}
	}
	if ShouldSkipRetryAfterChannelAffinityFailure(c) {
		source := RequestPolicy(c).SessionModeSource
		if source == "" {
			source = "session_rule"
		}
		return PolicyDecision{Action: "stop", Reason: "strict_session", Source: source}
	}
	if GetChannelConstraints(c).SuppressesRetry() || bedrockWebToolsPinned(c) || c.GetInt(computerToolsetUpstreamKey) != 0 {
		return PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}
	}
	if common.GetContextKeyBool(c, constant.ContextKeyStreamStarted) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	if types.IsChannelError(err) {
		return PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}
	}
	if types.IsSkipRetryError(err) {
		return PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}
	}
	if retryTimes <= 0 {
		return PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}
	}
	code := err.StatusCode
	if code >= 200 && code < 300 {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	if code < 100 || code > 599 {
		return PolicyDecision{Action: "retry", Reason: "unrecognized_status", Source: "system"}
	}
	if operation_setting.IsAlwaysSkipRetryCode(err.GetErrorCode()) || operation_setting.IsAlwaysSkipRetryStatusCode(code) {
		return PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}
	}
	if operation_setting.ShouldRetryByStatusCode(code) {
		return PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}
	}
	return PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}
}

func ShouldRetryRelayError(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) bool {
	return DecideRelayRetry(c, openaiErr, retryTimes).Action == "retry"
}

// ProcessChannelError logs an upstream channel error and, when the disable
// rules match, schedules disabling the channel or its key. It reports whether a
// disable was scheduled.
func ProcessChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) (disableScheduled bool) {
	if err == nil {
		return false
	}
	upstreamURLs := common.UpstreamAddresses(c)
	logger.LogError(c, common.LogText("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.MaskSensitiveErrorWithStatusCode(upstreamURLs...))))
	// A supplemental upstream failure is not evidence that the primary key failed.
	if c.GetInt(computerToolsetUpstreamKey) == 0 && ShouldDisableChannel(err) && channelError.AutoBan {
		disable := true
		// A key of a multi-key channel survives transient balance errors until it
		// fails with them several times in a row.
		if channelError.IsMultiKey && channelError.UsingKey != "" && IsBalanceExhaustedError(err) {
			failures, reached := ReachedKeyBalanceFailureThreshold(channelError.ChannelId, channelError.UsingKey)
			disable = reached
			if !reached {
				logger.LogWarn(c, common.LogText("channel #%d key balance failure %d/%d, key stays enabled", channelError.ChannelId, failures, operation_setting.MultiKeyBalanceFailureThreshold))
			}
		}
		if disable {
			reason := err.MaskSensitiveErrorWithStatusCode(upstreamURLs...)
			gopool.Go(func() {
				DisableChannel(channelError, reason)
			})
			disableScheduled = true
		}
	}

	RecordRelayErrorLog(c, channelError.ChannelId, err, relayInfo)
	return disableScheduled
}

// RecordRelayErrorLog writes the error log of a failed relay request when
// error logs are on. channelId is 0 for a request that reached no channel.
func RecordRelayErrorLog(c *gin.Context, channelId int, err *types.NewAPIError, relayInfo *relaycommon.RelayInfo) {
	if !constant.ErrorLogEnabled || !types.IsRecordErrorLog(err) {
		return
	}
	userId := c.GetInt("id")
	tokenName := c.GetString("token_name")
	modelName := c.GetString("original_model")
	tokenId := c.GetInt("token_id")
	userGroup := c.GetString("group")
	other := model.NewLogOther()
	if c.Request != nil && c.Request.URL != nil {
		other.SetPublic("request_path", c.Request.URL.Path)
	}
	privacy := common.NewUpstreamErrorPrivacy(c)
	// The log's owner sees the error the client got.
	if public := PassthroughClaudeError(c, err); public != nil {
		if public.Error() != err.Error() {
			other.SetAdmin("reject_reason", privacy.MaskAddresses(fmt.Sprintf("status_code=%d, %s: %s", err.StatusCode, err.ToClaudeError().Type, err.Error())))
		}
		err = public
	}
	other.SetPublic("error_type", err.GetErrorType())
	other.SetPublic("error_code", err.GetErrorCode())
	other.SetPublic("status_code", err.StatusCode)
	if relayInfo != nil && relayInfo.USD != nil {
		other.SetPublic("billing_currency", "USD")
	}
	AppendRelayLogAdminInfo(c, relayInfo, other)
	appendRequestPluginRecord(relayInfo, other)
	AppendResponseModelLogInfo(relayInfo, other)
	AppendTaskPluginContextAuditInfo(c, other)
	startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	if startTime.IsZero() {
		startTime = time.Now()
	}
	useTimeSeconds := int(time.Since(startTime).Seconds())
	// Keep the client's own parameters readable; only upstream addresses are
	// masked. Users' log views hide upstream balance errors separately.
	content := fmt.Sprintf("status_code=%d, %s", err.StatusCode, privacy.MaskAddresses(err.Error()))
	model.RecordErrorLog(c, userId, channelId, modelName, tokenName, content, tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
}

// claudeErrorTypes are the error types the Anthropic API documents, except those
// about the account of the API key: the key is the upstream's, not the client's.
var claudeErrorTypes = []string{
	"invalid_request_error",
	"permission_error",
	"not_found_error",
	"conflict_error",
	"request_too_large",
	"rate_limit_error",
	"api_error",
	"timeout_error",
	"overloaded_error",
}

var (
	// The rate limit error of the official API names the organization of the key.
	claudeOrganizationId = regexp.MustCompile(`(?i)(\borg(?:anization)?\b[^0-9a-z]{1,4})[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)
	// What a relay writes about itself or the cloud behind it, besides its
	// accounts; see common.IsUpstreamAccountError. Relays give such errors
	// official types too.
	relayErrorWording = regexp.MustCompile(`(?i)\bupstream\b|\bbedrock\b|\bpublisher model\b|令牌`)
)

// PublicRelayError returns the error a client gets in place of apiErr, or nil
// when it gets apiErr itself: the gateway's own errors, and an upstream's errors
// about the request. An error about the gateway's account at the upstream gives
// way to a general message on every channel, whatever the client asks for with
// common.RelayErrorPassthroughHeader.
func PublicRelayError(c *gin.Context, apiErr *types.NewAPIError) *types.NewAPIError {
	if public := PassthroughClaudeError(c, apiErr); public != nil {
		return public
	}
	if apiErr == nil || RelayErrorSource(apiErr) == "local" || !common.IsUpstreamAccountError(apiErr.StatusCode, apiErr.Error()) {
		return nil
	}
	return generalRelayError(c, apiErr.StatusCode)
}

// generalRelayError tells a client that the upstream failed and nothing else.
func generalRelayError(c *gin.Context, upstreamStatus int) *types.NewAPIError {
	status := common.PublicUpstreamAccountStatus(upstreamStatus)
	return types.WithClaudeError(types.ClaudeError{
		Type:    types.ClaudeErrorTypeForStatus(status),
		Message: common.PublicRelayFailureMessage(c.GetString(common.RequestIdKey)),
	}, status)
}

// PassthroughClaudeError returns the error the client of a channel with
// claude_error_passthrough gets, or nil when the setting is off or apiErr is the
// gateway's own, such as a user without balance. An error of the official API
// keeps its type, message and status, without the request IDs of the relays it
// passed. Any other failure says something about the upstream, so a general
// message with the gateway's request ID replaces it.
func PassthroughClaudeError(c *gin.Context, apiErr *types.NewAPIError) *types.NewAPIError {
	settings, _ := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
	if apiErr == nil || !settings.ClaudeErrorPassthrough || RelayErrorSource(apiErr) == "local" {
		return nil
	}
	if message, errorType := officialClaudeError(apiErr); errorType != "" {
		return types.WithClaudeError(types.ClaudeError{Type: errorType, Message: message}, apiErr.StatusCode)
	}
	return generalRelayError(c, apiErr.StatusCode)
}

// officialClaudeError returns the message and type of an error the official API
// wrote, or an empty type for any other error.
func officialClaudeError(apiErr *types.NewAPIError) (message, errorType string) {
	// The gateway's own report of an unreachable upstream or unreadable answer
	// has one of its codes.
	if openAIError, ok := apiErr.RelayError.(types.OpenAIError); ok {
		if _, own := openAIError.Code.(types.ErrorCode); own {
			return "", ""
		}
	}
	errorType = apiErr.ToClaudeError().Type
	if errorType == string(types.ErrorTypeUpstreamError) {
		// A relay's stand-in for a type it did not get.
		errorType = types.ClaudeErrorTypeForStatus(apiErr.StatusCode)
	}
	message = common.TrimRelayRequestIds(apiErr.Error())
	if !slices.Contains(claudeErrorTypes, errorType) || relayErrorWording.MatchString(message) || common.IsUpstreamAccountError(apiErr.StatusCode, message) {
		return "", ""
	}
	return claudeOrganizationId.ReplaceAllString(message, "${1}***"), errorType
}
