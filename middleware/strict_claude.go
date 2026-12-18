package middleware

import (
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// One group, one operator-configured supplier endpoint, one key. This pins
// the gateway's hop only: it cannot attest to the supplier's internal route.
func distributeStrictClaude(c *gin.Context, group, name string) {
	path := c.Request.URL.Path
	if c.Request.Method != http.MethodPost || (path != "/v1/messages" && path != "/v1/messages/count_tokens") {
		abortWithOpenAiMessage(c, http.StatusBadRequest, "This group requires the Claude Messages endpoint")
		return
	}
	constraints := service.GetChannelConstraints(c)
	if len(constraints.Pins) != 0 || group != common.GetContextKeyString(c, constant.ContextKeyUsingGroup) {
		abortWithOpenAiMessage(c, http.StatusForbidden, "Conflicting route for dedicated group")
		return
	}
	// Consult existing session policy without reassigning or refreshing
	// its binding. SetupContext merges the matched rule's template.
	preferred, bound := service.GetPreferredChannelByAffinity(c, name, group)
	ch := strictClaudeChannel(group, name, constraints.Filters)
	if ch == nil || (bound && preferred != ch.Id) ||
		SetupContextForSelectedChannel(c, ch, name) != nil ||
		!strictTransportOverridesOnly(common.GetContextKeyStringMap(c, constant.ContextKeyChannelParamOverride), true) {
		abortWithOpenAiMessage(c, http.StatusServiceUnavailable, "Dedicated Claude route unavailable")
		return
	}
	// Never mutate the cached channel: other groups can use that same row.
	settings := ch.GetSetting()
	settings.PassThroughBodyEnabled = true
	// Do not force upstream streaming or rebuild a JSON answer from SSE.
	common.SetContextKey(c, constant.ContextKeyChannelParamOverride, map[string]any{})
	// Count and generation must append their respective paths to the same root.
	root := strings.TrimSuffix(strings.TrimRight(ch.GetBaseURL(), "/"), "/v1")
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, root)
	other := ch.GetOtherSettings()
	common.SetContextKey(c, constant.ContextKeyChannelSetting, settings)
	common.SetContextKey(c, constant.ContextKeyChannelOtherSetting, dto.ChannelOtherSettings{
		ClaudeClientVersionCheck: other.ClaudeClientVersionCheck,
		ClaudeSystemBinding:      other.ClaudeSystemBinding,
		ClaudeSignatureCheck:     other.ClaudeSignatureCheck,
		ClaudeRequiredFields:     true,
		ClaudeUpstreamRejections: other.ClaudeUpstreamRejections,
		AllowServiceTier:         other.AllowServiceTier,
		AllowInferenceGeo:        other.AllowInferenceGeo,
		AllowSpeed:               other.AllowSpeed,
		ToolLossPolicy:           other.ToolLossPolicy,
	})
	constraints.AddPin(taskdto.ChannelPin{ChannelId: ch.Id, Source: "strict_claude", RetryMode: taskdto.PinRetrySingleAttempt})
	common.SetContextKey(c, constant.ContextKeyStrictClaude, true)
	common.SetContextKey(c, constant.ContextKeyRequestStartTime, time.Now())
	c.Next()
}

func strictClaudeChannel(group, name string, filters []taskdto.ChannelFilter) *model.Channel {
	const id = service.StrictClaudeChannelID
	if os.Getenv("CLAUDE_STRICT_CHANNEL_ID") != strconv.Itoa(id) || !strings.HasPrefix(name, "claude-") || common.TLSInsecureSkipVerify {
		return nil
	}
	ch, err := model.CacheGetChannel(id)
	if err != nil || ch == nil || ch.Id != id || ch.Status != common.ChannelStatusEnabled || ch.Type != constant.ChannelTypeAnthropic ||
		ch.ChannelInfo.IsMultiKey || strings.TrimSpace(ch.Key) == "" || strings.ContainsAny(ch.Key, "\r\n") || ch.BaseURL == nil || ch.ValidateSettings() != nil ||
		!slices.Contains(ch.GetGroups(), group) || !slices.Contains(ch.GetModels(), name) || !model.IsChannelEnabledForGroupModel(group, name, id) {
		return nil
	}
	if ok, _ := model.ChannelSatisfiesFilters(ch, name, filters); !ok {
		return nil
	}
	base, err := url.Parse(*ch.BaseURL)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || strings.Contains(*ch.BaseURL, "#") {
		return nil
	}
	// Fail closed rather than silently disabling an operator's policies.
	settings := ch.GetSetting()
	other := ch.GetOtherSettings()
	if settings.TLSInsecureSkipVerify || settings.Proxy != "" || settings.SystemPrompt != "" || len(settings.RequestPlugins) != 0 ||
		other.ClaudeSafetyRefusal || other.ClaudeOfficialParams {
		return nil
	}
	// GetParamOverride logs bad JSON and returns an empty map. Do not let
	// invalid configuration be mistaken for an empty override.
	if raw := ch.ParamOverride; raw != nil && *raw != "" {
		var parsed map[string]any
		if common.UnmarshalJsonStr(*raw, &parsed) != nil || parsed == nil || !strictTransportOverridesOnly(parsed, false) {
			return nil
		}
	}
	for _, override := range []*string{ch.ModelMapping, ch.StatusCodeMapping, ch.HeaderOverride} {
		if override != nil && strings.TrimSpace(*override) != "" && strings.TrimSpace(*override) != "{}" {
			return nil
		}
	}
	return ch
}

// Ignore only force-stream compatibility operations and optional affinity
// header forwarding. Keep the native header allowlist; never forward extra
// request headers from the template. A rejection or other edit fails closed.
func strictTransportOverridesOnly(overrides map[string]any, withAffinity bool) bool {
	if len(overrides) == 0 {
		return true
	}
	ops, ok := overrides["operations"].([]any)
	if !ok || len(overrides) != 1 || len(ops) == 0 {
		return false
	}
	for _, raw := range ops {
		op, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		if withAffinity && op["mode"] == "pass_headers" && op["keep_origin"] == true {
			continue
		}
		if op["mode"] != "set" || op["path"] != "stream" || op["value"] != true {
			return false
		}
	}
	return true
}
