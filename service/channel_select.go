package service

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func GetChannelConstraints(c *gin.Context) *dto.ChannelConstraints {
	if c == nil {
		return &dto.ChannelConstraints{}
	}
	if existing, ok := common.GetContextKeyType[*dto.ChannelConstraints](c, constant.ContextKeyChannelConstraints); ok && existing != nil {
		return existing
	}
	constraints := &dto.ChannelConstraints{}
	common.SetContextKey(c, constant.ContextKeyChannelConstraints, constraints)
	return constraints
}

func AppendTaskPluginIdentityFilter(c *gin.Context, pluginKey string) {
	if c == nil {
		return
	}
	channelTypes, pluginKeys := pinnedTaskPluginIdentities(c, pluginKey)
	filter := dto.ChannelFilter{
		Kind:                   dto.FilterTaskPluginIdentity,
		TaskPluginKey:          pluginKey,
		TaskPluginChannelTypes: channelTypes,
		TaskPluginKeys:         pluginKeys,
	}
	if c.Request != nil && c.Request.URL != nil {
		// An ordinary request may run on a plugin channel whose relay routes serve its path.
		filter.RequestPath = c.Request.URL.Path
	}
	GetChannelConstraints(c).AddFilter(filter)
}

type RetryParam struct {
	Ctx          *gin.Context
	TokenGroup   string
	ModelName    string
	RequestPath  string
	Retry        *int
	resetNextTry bool
}

func (p *RetryParam) GetRetry() int {
	if p.Retry == nil {
		return 0
	}
	return *p.Retry
}

func (p *RetryParam) SetRetry(retry int) {
	p.Retry = &retry
}

func (p *RetryParam) IncreaseRetry() {
	if p.resetNextTry {
		p.resetNextTry = false
		return
	}
	if p.Retry == nil {
		p.Retry = new(int)
	}
	*p.Retry++
}

func (p *RetryParam) ResetRetryNextTry() {
	p.resetNextTry = true
}

// CacheGetRandomSatisfiedChannel tries to get a random channel that satisfies the requirements.
// 尝试获取一个满足要求的随机渠道。
//
// For "auto" tokenGroup with cross-group Retry enabled:
// 对于启用了跨分组重试的 "auto" tokenGroup：
//
//   - Each group will exhaust all its priorities before moving to the next group.
//     每个分组会用完所有优先级后才会切换到下一个分组。
//
//   - Uses ContextKeyAutoGroupIndex to track current group index.
//     使用 ContextKeyAutoGroupIndex 跟踪当前分组索引。
//
//   - Uses ContextKeyAutoGroupRetryIndex to track the global Retry count when current group started.
//     使用 ContextKeyAutoGroupRetryIndex 跟踪当前分组开始时的全局重试次数。
//
//   - priorityRetry = Retry - startRetryIndex, represents the priority level within current group.
//     priorityRetry = Retry - startRetryIndex，表示当前分组内的优先级级别。
//
//   - When GetRandomSatisfiedChannel returns nil (priorities exhausted), moves to next group.
//     当 GetRandomSatisfiedChannel 返回 nil（优先级用完）时，切换到下一个分组。
//
// Example flow (2 groups, each with 2 priorities, RetryTimes=3):
// 示例流程（2个分组，每个有2个优先级，RetryTimes=3）：
//
//	Retry=0: GroupA, priority0 (startRetryIndex=0, priorityRetry=0)
//	         分组A, 优先级0
//
//	Retry=1: GroupA, priority1 (startRetryIndex=0, priorityRetry=1)
//	         分组A, 优先级1
//
//	Retry=2: GroupA exhausted → GroupB, priority0 (startRetryIndex=2, priorityRetry=0)
//	         分组A用完 → 分组B, 优先级0
//
//	Retry=3: GroupB, priority1 (startRetryIndex=2, priorityRetry=1)
//	         分组B, 优先级1
func CacheGetRandomSatisfiedChannel(param *RetryParam) (*model.Channel, string, error) {
	filters := GetChannelConstraints(param.Ctx).Filters
	affinityRetryOffset := param.Ctx.GetInt(ginKeyChannelAffinityRetryOffset)

	if param.TokenGroup == "auto" {
		userGroup := common.GetContextKeyString(param.Ctx, constant.ContextKeyUserGroup)
		autoGroups := GetRequestAutoGroups(param.Ctx, userGroup)
		if len(autoGroups) == 0 {
			return nil, param.TokenGroup, errors.New("auto groups is not enabled")
		}

		// startGroupIndex: the group index to start searching from
		// startGroupIndex: 开始搜索的分组索引
		startGroupIndex := 0
		crossGroupRetry := common.GetContextKeyBool(param.Ctx, constant.ContextKeyTokenCrossGroupRetry)

		if lastGroupIndex, exists := common.GetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex); exists {
			if idx, ok := lastGroupIndex.(int); ok {
				startGroupIndex = idx
			}
		}

		// A later group can still serve the model after an earlier lookup fails.
		var lookupErr error
		for i := startGroupIndex; i < len(autoGroups); i++ {
			autoGroup := autoGroups[i]
			// Calculate priorityRetry for current group
			// 计算当前分组的 priorityRetry
			groupRetry := param.GetRetry()
			// A new group starts from its highest priority without the affinity offset.
			if i > startGroupIndex {
				groupRetry = 0
			}
			priorityRetry := max(groupRetry-affinityRetryOffset, 0)
			logger.LogDebug(param.Ctx, "Auto selecting group: %s, priorityRetry: %d", autoGroup, priorityRetry)

			candidate, groupErr := model.GetRandomSatisfiedChannel(
				autoGroup,
				param.ModelName,
				priorityRetry,
				filters,
			)
			if groupErr != nil {
				lookupErr = groupErr
			}
			if groupErr != nil || candidate == nil {
				// Current group has no available channel for this model, try next group
				// 当前分组没有该模型的可用渠道，尝试下一个分组
				logger.LogDebug(param.Ctx, "No available channel in group %s for model %s at priorityRetry %d, trying next group", autoGroup, param.ModelName, priorityRetry)
				// 重置状态以尝试下一个分组
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i+1)
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupRetryIndex, 0)
				// Reset retry counter so outer loop can continue for next group
				// 重置重试计数器，以便外层循环可以为下一个分组继续
				param.SetRetry(0)
				affinityRetryOffset = 0
				param.Ctx.Set(ginKeyChannelAffinityRetryOffset, 0)
				continue
			}
			common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroup, autoGroup)
			logger.LogDebug(param.Ctx, "Auto selected group: %s", autoGroup)

			// Prepare state for next retry
			// 为下一次重试准备状态
			if crossGroupRetry && groupRetry >= common.RetryTimes {
				// Current group has exhausted all retries, prepare to switch to next group
				// This request still uses current group, but next retry will use next group
				// 当前分组已用完所有重试次数，准备切换到下一个分组
				// 本次请求仍使用当前分组，但下次重试将使用下一个分组
				logger.LogDebug(param.Ctx, "Current group %s retries exhausted (groupRetry=%d >= RetryTimes=%d), preparing switch to next group for next retry", autoGroup, groupRetry, common.RetryTimes)
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i+1)
				// Reset retry counter so outer loop can continue for next group
				// 重置重试计数器，以便外层循环可以为下一个分组继续
				param.SetRetry(0)
				param.ResetRetryNextTry()
				param.Ctx.Set(ginKeyChannelAffinityRetryOffset, 0)
			} else {
				// Stay in current group, save current state
				// 保持在当前分组，保存当前状态
				common.SetContextKey(param.Ctx, constant.ContextKeyAutoGroupIndex, i)
			}
			return candidate, autoGroup, nil
		}
		return nil, param.TokenGroup, lookupErr
	}

	channel, err := model.GetRandomSatisfiedChannel(
		param.TokenGroup,
		param.ModelName,
		max(param.GetRetry()-affinityRetryOffset, 0),
		filters,
	)
	if err != nil {
		return nil, param.TokenGroup, err
	}
	return channel, param.TokenGroup, nil
}

func pinnedTaskPluginIdentities(c *gin.Context, expected string) ([]int, []string) {
	if c == nil || expected == "" {
		return nil, nil
	}
	// A shared host endpoint and a native route several plugins declare both
	// admit a channel of any candidate.
	var generation *jsplugin.RoutingGeneration
	var candidates []*jsplugin.LoadedPlugin
	if value, exists := c.Get(jsplugin.ContextKeyPinnedEndpoint); exists {
		if pinned, ok := value.(jsplugin.PinnedEndpoint); ok && len(pinned.Candidates) > 1 {
			generation = pinned.Generation
			for _, candidate := range pinned.Candidates {
				candidates = append(candidates, candidate.Plugin)
			}
		}
	} else if value, exists := c.Get(jsplugin.ContextKeyPinnedRoute); exists {
		if pinned, ok := value.(jsplugin.PinnedRoute); ok && len(pinned.Candidates) > 1 {
			generation = pinned.Generation
			for _, candidate := range pinned.Candidates {
				candidates = append(candidates, candidate.Plugin)
			}
		}
	}
	if generation != nil {
		expectedFound := false
		channelTypes := make([]int, 0, len(candidates))
		pluginKeys := make([]string, 0, len(candidates))
		seen := make(map[int]struct{}, len(candidates))
		for _, candidate := range candidates {
			if candidate == nil {
				continue
			}
			if candidate.Meta.Key == expected {
				expectedFound = true
			}
			pluginKeys = append(pluginKeys, candidate.Meta.Key)
			for _, channelType := range candidate.Meta.ChannelTypes {
				if _, duplicate := seen[channelType]; duplicate {
					continue
				}
				seen[channelType] = struct{}{}
				channelTypes = append(channelTypes, channelType)
			}
		}
		if expectedFound {
			return channelTypes, pluginKeys
		}
	}
	value, exists := c.Get(jsplugin.ContextKeyPinnedPlugin)
	pinned, ok := value.(jsplugin.PinnedPlugin)
	if !exists || !ok || pinned.Generation == nil || pinned.Plugin == nil || pinned.Plugin.Meta.Key != expected {
		return nil, nil
	}
	channelTypes := make([]int, 0, len(pinned.Plugin.Meta.ChannelTypes))
	for _, channelType := range pinned.Plugin.Meta.ChannelTypes {
		if channelType == 0 || channelType == constant.ChannelTypeTaskPlugin {
			continue
		}
		channelTypes = append(channelTypes, channelType)
	}
	return channelTypes, []string{expected}
}

// ChannelSelectError explains why SelectChannelForRequest found no channel.
// Callers render it for their transport: the HTTP distributor localizes
// MessageID with its own helpers and the Responses WebSocket relay wraps it in
// a NewAPIError. Message is set instead of MessageID when the text is a fixed
// error code that clients match on.
type ChannelSelectError struct {
	StatusCode int
	Code       types.ErrorCode
	MessageID  string
	Params     map[string]any
	Message    string
	// FilterKind and Channel identify a candidate rejected by request filters.
	FilterKind dto.ChannelFilterKind
	Channel    *model.Channel
	// NoAvailableChannel lets the distributor log any plugins claiming the model.
	NoAvailableChannel bool
}

// StrictClaudeChannelID is the only permitted transport in this rollout.
// A configured ID is an assertion, never authority to redirect a token.
const StrictClaudeChannelID = 177

// Use only the identity and group resolved by TokenAuth. An explicit
// token group overrides the account's group; auto-pool selection does not
// enroll a request. The distributor rejects conflicting effective groups.
func claudeTrackingGroup(c *gin.Context) string {
	group := strings.TrimSpace(os.Getenv("CLAUDE_STRICT_GROUP"))
	if c == nil || group == "" || group == "auto" || group == "default" {
		return ""
	}
	token := common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	if token <= 0 {
		return ""
	}
	requestGroup := common.GetContextKeyString(c, constant.ContextKeyTokenGroup)
	if configured, ok := os.LookupEnv("CLAUDE_STRICT_USER_ID"); ok {
		// Never fall back to a stale canary if the account setting is invalid.
		user := common.GetContextKeyInt(c, constant.ContextKeyUserId)
		if user <= 0 || strconv.Itoa(user) != configured {
			return ""
		}
		if requestGroup == "" {
			requestGroup = common.GetContextKeyString(c, constant.ContextKeyUserGroup)
		}
	} else if strconv.Itoa(token) != os.Getenv("CLAUDE_STRICT_TOKEN_ID") {
		// Retain the old opt-in only for installations without the new selector.
		return ""
	}
	if requestGroup != group {
		return ""
	}
	return group
}

// ClaudeHistoryRoute identifies the last transport, not the billing channel.
// The fingerprint never stores the supplier address or key in the cache.
// Route selection can cover an account, but history remains isolated by
// token: one client must not bind another client's conversation.
func ClaudeHistoryRoute(c *gin.Context) (scope, route string) {
	group := claudeTrackingGroup(c)
	if group == "" || group != common.GetContextKeyString(c, constant.ContextKeyUsingGroup) ||
		common.GetContextKeyInt(c, constant.ContextKeyChannelId) != StrictClaudeChannelID ||
		os.Getenv("CLAUDE_STRICT_CHANNEL_ID") != strconv.Itoa(StrictClaudeChannelID) {
		return "", ""
	}
	token := common.GetContextKeyInt(c, constant.ContextKeyTokenId)
	id := c.GetInt(computerToolsetUpstreamKey)
	if id == 0 {
		id = common.GetContextKeyInt(c, constant.ContextKeyChannelId)
	}
	base := strings.TrimSuffix(strings.TrimRight(common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl), "/"), "/v1")
	key := common.GetContextKeyString(c, constant.ContextKeyChannelKey)
	scope = common.GenerateHMAC(fmt.Sprintf("claude history v1\n%d\n%d\n%s", common.GetContextKeyInt(c, constant.ContextKeyUserId), token, group))
	if id <= 0 || base == "" || key == "" {
		return scope, ""
	}
	return scope, common.GenerateHMAC(fmt.Sprintf("claude transport v1\n%d\n%s\n%s", id, base, key))
}

// StrictClaudeGroup requires an account or legacy canary selector. A group
// name alone never activates strict routing.
func StrictClaudeGroup(c *gin.Context) string {
	// During an explicitly requested warm-up, observe the old route without
	// changing selection. Existing sessions may otherwise lack origin proof.
	if os.Getenv("CLAUDE_STRICT_PREWARM") == "1" {
		return ""
	}
	return claudeTrackingGroup(c)
}

// SelectChannelForRequest resolves the channel for one attempt with the rules
// shared by the HTTP distributor and the Responses WebSocket relay: a pinned
// channel wins, then session affinity (first attempt only), then a random
// eligible channel; every candidate must satisfy the request's channel
// filters. The group the channel was chosen from is returned for auto-group
// callers. The caller still applies SetupContextForSelectedChannel.
func SelectChannelForRequest(c *gin.Context, modelName string, retry *RetryParam) (*model.Channel, string, *ChannelSelectError) {
	// The dedicated group is handled only by the Messages distributor. In
	// particular the Responses WebSocket entry must not select a fallback.
	if StrictClaudeGroup(c) != "" {
		return nil, "", &ChannelSelectError{StatusCode: http.StatusBadRequest, Code: types.ErrorCodeInvalidRequest, Message: "This group requires the Claude Messages endpoint"}
	}
	constraints := GetChannelConstraints(c)
	if pin, found, overridden := constraints.ResolvedPin(); found {
		for _, lost := range overridden {
			logger.LogWarn(c, common.LogText(
				"channel pin overridden: winning_source=%s winning_channel_id=%d overridden_source=%s overridden_channel_id=%d",
				pin.Source, pin.ChannelId, lost.Source, lost.ChannelId,
			))
		}
		channel, err := model.CacheGetChannel(pin.ChannelId)
		if err != nil {
			return nil, "", pinnedChannelUnavailable(pin, http.StatusBadRequest, i18n.MsgDistributorInvalidChannelId)
		}
		if channel.Status != common.ChannelStatusEnabled {
			return nil, "", pinnedChannelUnavailable(pin, http.StatusForbidden, i18n.MsgDistributorChannelDisabled)
		}
		if ok, kind := model.ChannelSatisfiesFilters(channel, modelName, constraints.Filters); !ok {
			return nil, "", &ChannelSelectError{
				StatusCode: http.StatusBadRequest, Code: types.ErrorCode(kind), MessageID: i18n.MsgDistributorNoAvailableChannel,
				Params:     map[string]any{"Group": common.GetContextKeyString(c, constant.ContextKeyUsingGroup), "Model": modelName},
				FilterKind: kind, Channel: channel,
			}
		}
		return channel, "", nil
	}

	usingGroup := retry.TokenGroup
	var channel *model.Channel
	var selectGroup string
	if retry.GetRetry() == 0 {
		if preferredChannelID, found := GetPreferredChannelByAffinity(c, modelName, usingGroup); found {
			affinityUsable := false
			preferred, err := model.CacheGetChannel(preferredChannelID)
			affinitySatisfied := false
			if err == nil && preferred != nil && preferred.Status == common.ChannelStatusEnabled {
				affinitySatisfied, _ = model.ChannelSatisfiesFilters(preferred, modelName, constraints.Filters)
			}
			if affinitySatisfied {
				if usingGroup == "auto" {
					userGroup := common.GetContextKeyString(c, constant.ContextKeyUserGroup)
					for _, g := range GetRequestAutoGroups(c, userGroup) {
						if model.IsChannelEnabledForGroupModel(g, modelName, preferred.Id) {
							selectGroup = g
							common.SetContextKey(c, constant.ContextKeyAutoGroup, g)
							channel = preferred
							affinityUsable = true
							MarkChannelAffinityUsed(c, g, preferred.Id)
							break
						}
					}
				} else if model.IsChannelEnabledForGroupModel(usingGroup, modelName, preferred.Id) {
					channel = preferred
					selectGroup = usingGroup
					affinityUsable = true
					MarkChannelAffinityUsed(c, usingGroup, preferred.Id)
				}
			}
			if !affinityUsable && !ShouldKeepChannelAffinityOnChannelDisabled() {
				ClearCurrentChannelAffinityCache(c)
			}
			if !affinityUsable && RequestPolicy(c).SessionMode == "strict" {
				return nil, "", &ChannelSelectError{StatusCode: http.StatusServiceUnavailable, Message: "strict_session_binding_unavailable"}
			}
		}
	}

	if channel == nil {
		var err error
		var configured bool
		channel, selectGroup, err = CacheGetRandomSatisfiedChannel(retry)
		if channel == nil && err == nil {
			groups := []string{usingGroup}
			if usingGroup == "auto" {
				groups = GetRequestAutoGroups(c, common.GetContextKeyString(c, constant.ContextKeyUserGroup))
			}
			configured, err = model.IsModelConfiguredForGroups(groups, modelName)
		}
		if err != nil {
			showGroup := usingGroup
			if usingGroup == "auto" {
				showGroup = fmt.Sprintf("auto(%s)", selectGroup)
			}
			return nil, selectGroup, &ChannelSelectError{
				StatusCode: http.StatusServiceUnavailable, Code: types.ErrorCodeModelNotFound, MessageID: i18n.MsgDistributorGetChannelFailed,
				Params: map[string]any{"Group": showGroup, "Model": modelName, "Error": err.Error()},
			}
		}
		if channel == nil {
			status, messageID := http.StatusNotFound, i18n.MsgDistributorModelNotFound
			if configured {
				status, messageID = http.StatusServiceUnavailable, i18n.MsgDistributorNoAvailableChannel
			}
			return nil, selectGroup, &ChannelSelectError{
				StatusCode: status, Code: types.ErrorCodeModelNotFound, MessageID: messageID,
				Params: map[string]any{"Group": usingGroup, "Model": modelName}, NoAvailableChannel: true,
			}
		}
	}
	if ok, kind := model.ChannelSatisfiesFilters(channel, modelName, constraints.Filters); !ok {
		return nil, selectGroup, &ChannelSelectError{
			StatusCode: http.StatusServiceUnavailable, Code: types.ErrorCodeModelNotFound, MessageID: i18n.MsgDistributorNoAvailableChannel,
			Params:     map[string]any{"Group": common.GetContextKeyString(c, constant.ContextKeyUsingGroup), "Model": modelName},
			FilterKind: kind, Channel: channel, NoAvailableChannel: true,
		}
	}
	return channel, selectGroup, nil
}

// Origin-task pins report a fixed code so task polling can tell a retired
// channel from a malformed request.
func pinnedChannelUnavailable(pin dto.ChannelPin, statusCode int, messageID string) *ChannelSelectError {
	if pin.Source == dto.PinSourceOriginTask {
		return &ChannelSelectError{StatusCode: http.StatusBadRequest, Code: "origin_task_channel_disabled", Message: "origin_task_channel_disabled"}
	}
	return &ChannelSelectError{StatusCode: statusCode, MessageID: messageID}
}

// AppendUsedChannel records an attempted channel in the request's channel
// trail, which the retry log and the consume log's admin_info both read.
func AppendUsedChannel(c *gin.Context, channelID int) {
	c.Set("use_channel", append(c.GetStringSlice("use_channel"), fmt.Sprintf("%d", channelID)))
}

// Hosted web tools on this channel must stay with the same upstream, even
// when a search target is configured or the provider returns a retryable error.
const bedrockOnlyChannelID = 130

func isHostedWebTool(toolType string) bool {
	return strings.HasPrefix(toolType, "web_search") || strings.HasPrefix(toolType, "web_fetch")
}

// bedrockWebToolsPinned checks only failed attempts on the protected channel.
// Read the tool declarations, not the prompt or the names of client-side
// functions. If the body is unavailable, don't risk a cross-channel retry.
func bedrockWebToolsPinned(c *gin.Context) bool {
	if common.GetContextKeyInt(c, constant.ContextKeyChannelId) != bedrockOnlyChannelID {
		return false
	}
	if c.Request == nil {
		return true
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return true
	}
	fields, err := common.ReadBodyJSONFields(storage, "web_search_options", "tools")
	if err != nil || fields[0].IsObject() {
		return true
	}
	for _, tool := range fields[1].Array() {
		if isHostedWebTool(tool.Get("type").String()) {
			return true
		}
	}
	return false
}

// WebSearchChannel returns the channel that sends a request using web search or
// web fetch. Except for the Bedrock-only channel, an upstream that cannot
// search can name another channel in web_search_channel_id. The request goes there
// with that channel's own settings, and the user's group and price stay the
// same. Other requests, and a target that is disabled or lacks the model, stay
// on the selected channel.
func WebSearchChannel(c *gin.Context, channel *model.Channel, modelName string) *model.Channel {
	if channel == nil || channel.Id == bedrockOnlyChannelID {
		return channel
	}
	targetID := channel.GetOtherSettings().WebSearchChannelID
	if targetID <= 0 || targetID == channel.Id {
		return channel
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return channel
	}
	body, err := storage.Bytes()
	if err != nil || !bytes.Contains(body, []byte("web_search")) && !bytes.Contains(body, []byte("web_fetch")) {
		return channel
	}
	// Claude names the tools web_search_<version> and web_fetch_<version>, the
	// Responses API web_search, and chat completions asks with web_search_options.
	searches := gjson.GetBytes(body, "web_search_options").Exists()
	for _, tool := range gjson.GetBytes(body, "tools").Array() {
		if isHostedWebTool(tool.Get("type").String()) {
			searches = true
			break
		}
	}
	if !searches {
		return channel
	}
	target, err := model.CacheGetChannel(targetID)
	usable := err == nil && target.Status == common.ChannelStatusEnabled && slices.Contains(target.GetModels(), modelName)
	if usable {
		usable, _ = model.ChannelSatisfiesFilters(target, modelName, GetChannelConstraints(c).Filters)
	}
	if !usable {
		logger.LogWarn(c, common.LogText("web search channel unavailable, request stays on channel %d: web_search_channel_id=%d model=%s", channel.Id, targetID, modelName))
		return channel
	}
	logger.LogInfo(c, common.LogText("web search request sent to channel %d instead of channel %d", target.Id, channel.Id))
	return target
}

const computerToolsetUpstreamKey = "claude_computer_toolset_upstream"

// RouteClaudeComputerToolset keeps the selected channel's validation, billing,
// affinity and response path. Only the transport for this native Messages
// request changes. Never send a second request to obtain or replace usage.
func RouteClaudeComputerToolset(c *gin.Context, info *relaycommon.RelayInfo, body []byte) {
	if info.GetChannelID() != 177 || info.GetChannelType() != constant.ChannelTypeAnthropic ||
		info.RelayFormat != types.RelayFormatClaude || info.IsChannelTest || info.ChannelIsMultiKey ||
		c.Request == nil || c.Request.Method != http.MethodPost || c.Request.URL.Path != "/v1/messages" {
		return
	}
	name := info.OriginModelName
	targetID := info.ChannelOtherSettings.ClaudeComputerToolsetChannels[name]
	if targetID <= 0 || targetID == info.ChannelId || (name != "claude-haiku-5-5" && name != "claude-opus-4-8") ||
		info.UpstreamModelName != name || info.IsModelMapped || info.ChannelSetting.Proxy != "" ||
		info.ChannelSetting.TLSInsecureSkipVerify || info.ChannelSetting.PassThroughBodyEnabled ||
		len(info.RequestPluginHeaders) != 0 || len(relaycommon.GetEffectiveHeaderOverride(info)) != 0 {
		return
	}
	constraints := GetChannelConstraints(c)
	if _, pinned := common.GetContextKey(c, constant.ContextKeyChannelPinnedKeyIndex); len(constraints.Pins) != 0 || pinned {
		return
	}
	fields := gjson.GetManyBytes(body, "model", "tools")
	if fields[0].String() != name || !fields[1].IsArray() {
		return
	}
	found := false
	for _, tool := range fields[1].Array() {
		if tool.Get("type").String() == "computer_toolset_20260801" {
			found = true
			break
		}
	}
	if !found {
		return
	}

	// Only a plain, single-key Messages endpoint is eligible. Never carry
	// overrides or a proxy from one channel into another channel's transport.
	target, err := model.CacheGetChannel(targetID)
	if err != nil || target == nil || target.Status != common.ChannelStatusEnabled ||
		(target.Type != constant.ChannelTypeAnthropic && target.Type != constant.ChannelTypeSub2API) ||
		target.ChannelInfo.IsMultiKey || !slices.Contains(target.GetModels(), name) ||
		target.GetModelMapping() != "" || (target.HeaderOverride != nil && *target.HeaderOverride != "") ||
		(target.ParamOverride != nil && *target.ParamOverride != "") {
		return
	}
	if ok, _ := model.ChannelSatisfiesFilters(target, name, constraints.Filters); !ok {
		return
	}
	var cfg kitdto.ChannelSettings
	if target.Setting != nil && *target.Setting != "" && common.UnmarshalJsonStr(*target.Setting, &cfg) != nil {
		return
	}
	if cfg.Proxy != "" || cfg.TLSInsecureSkipVerify || cfg.PassThroughBodyEnabled || cfg.SystemPrompt != "" || len(cfg.RequestPlugins) != 0 {
		return
	}
	base := strings.TrimRight(target.GetBaseURL(), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return
	}
	key, _, keyErr := target.GetNextEnabledKey()
	if keyErr != nil || strings.TrimSpace(key) == "" {
		return
	}
	info.ChannelBaseUrl, info.ApiKey = base, key
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, base)
	common.SetContextKey(c, constant.ContextKeyChannelKey, key)
	c.Set(computerToolsetUpstreamKey, targetID)
	RequestPolicy(c).AddEvent(PolicyEvent{ChannelID: targetID, Group: info.UsingGroup,
		Decision: PolicyDecision{Action: "route", Reason: "computer_toolset", Source: "channel"}})
}
