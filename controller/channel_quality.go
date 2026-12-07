package controller

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/service/claudeprobe"
	"github.com/QuantumNous/new-api/setting/reasoning"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// qualityPingInterval keeps proxies from closing the stream during a slow probe.
const qualityPingInterval = 15 * time.Second

// maxPastedSignatureBytes bounds the text of an offline signature decode.
const maxPastedSignatureBytes = 2 << 20

// qualityTestSettings are the settings both kinds of quality tests take.
type qualityTestSettings struct {
	Models          []string            `json:"models"`
	Options         claudeprobe.Options `json:"options"`
	OfficialKey     string              `json:"official_key"`
	OfficialBaseURL string              `json:"official_base_url"`
}

// target starts a probe target from the settings. An official key replays
// signatures at an address the admin names, so that request is SSRF-protected.
func (s *qualityTestSettings) target() (claudeprobe.Target, error) {
	target := claudeprobe.Target{Options: s.Options}
	for _, name := range s.Models {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(target.Models, name) {
			target.Models = append(target.Models, name)
		}
	}
	if !slices.Contains([]string{"low", "medium", "high", "xhigh", "max"}, target.Options.Effort) {
		target.Options.Effort = ""
	}
	key := strings.TrimSpace(s.OfficialKey)
	if key == "" {
		return target, nil
	}
	endpoint, err := claudeMessagesURL(cmp.Or(strings.TrimSpace(s.OfficialBaseURL), constant.GetChannelBaseURL(constant.ChannelTypeAnthropic)))
	if err != nil {
		return target, err
	}
	if err := service.ValidateSSRFProtectedFetchURL(endpoint); err != nil {
		return target, err
	}
	target.Official = &claudeprobe.Official{Client: withoutRedirects(service.GetSSRFProtectedHTTPClient()), Endpoint: endpoint, Header: GetClaudeAuthHeader(key)}
	target.Secrets = append(target.Secrets, key)
	return target, nil
}

// TestChannelQuality probes a saved Claude channel and streams the results.
func TestChannelQuality(c *gin.Context) {
	var req struct {
		ChannelID int `json:"channel_id"`
		qualityTestSettings
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChannelID <= 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	// Naming an address to send requests to takes the same permission as testing
	// a custom endpoint.
	if strings.TrimSpace(req.OfficialKey) != "" && !authz.Can(c.GetInt("id"), c.GetInt("role"), authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "You are not allowed to use an official key")
		return
	}
	target, err := req.target()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if len(target.Models) == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if channel.Type == constant.ChannelTypeAws || channel.Type == constant.ChannelTypeVertexAi {
		common.ApiErrorT(c, "Quality tests need a channel that serves the Anthropic Messages API")
		return
	}

	key, _, keyErr := channel.GetNextEnabledKey()
	if keyErr != nil {
		common.ApiError(c, keyErr)
		return
	}
	key = strings.TrimSpace(key)
	headers := GetClaudeAuthHeader(key)
	if channel.Type != constant.ChannelTypeAnthropic {
		headers.Set("Authorization", "Bearer "+key)
	}
	if err := applyFetchModelsHeaderOverrides(channel, key, headers); err != nil {
		common.ApiError(c, err)
		return
	}
	setting := channel.GetSetting()
	client, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	baseURL := channel.GetBaseURL()
	if baseURL == "" {
		baseURL = constant.GetChannelBaseURL(channel.Type)
	}
	endpoint, err := claudeMessagesURL(baseURL)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if channel.GetOtherSettings().ClaudeBetaQuery {
		endpoint += "?beta=true"
	}

	// Probes name the model the way the relay would name it upstream.
	c.Set("model_mapping", channel.GetModelMapping())
	names := target.Models
	if target.Options.AllModels {
		for _, name := range channel.GetModels() {
			if strings.Contains(strings.ToLower(name), "claude") {
				names = append(names, name)
			}
		}
	}
	var upstreamModels []string
	for _, name := range names {
		info := &relaycommon.RelayInfo{
			OriginModelName: name,
			ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: reasoning.BaseModelName(name)},
		}
		if err := helper.ModelMappedHelper(c, info, nil); err != nil {
			common.ApiError(c, err)
			return
		}
		if !slices.Contains(upstreamModels, info.UpstreamModelName) {
			upstreamModels = append(upstreamModels, info.UpstreamModelName)
		}
	}

	target.Client, target.Endpoint, target.Header = client, endpoint, headers
	target.Secrets = append(target.Secrets, key)
	target.Model, target.Models = upstreamModels[0], upstreamModels
	streamQualityTest(c, target)
}

// TestCustomEndpointQuality probes an endpoint that is not saved as a channel.
// The results quote its replies, so the request goes through the SSRF-protected
// client. A proxy makes the connection itself; like the proxy of a channel, it
// is trusted to whoever may edit channel credentials.
func TestCustomEndpointQuality(c *gin.Context) {
	var req struct {
		BaseURL string `json:"base_url"`
		Key     string `json:"key"`
		Proxy   string `json:"proxy"`
		qualityTestSettings
	}
	err := c.ShouldBindJSON(&req)
	key := strings.TrimSpace(req.Key)
	if err != nil || key == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	target, err := req.target()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if target.Endpoint, err = claudeMessagesURL(req.BaseURL); err != nil {
		common.ApiError(c, err)
		return
	}
	if err := service.ValidateSSRFProtectedFetchURL(target.Endpoint); err != nil {
		common.ApiError(c, err)
		return
	}
	target.Client = service.GetSSRFProtectedHTTPClient()
	if strings.TrimSpace(req.Proxy) != "" {
		if err := service.ValidateProxyURL(req.Proxy); err != nil {
			common.ApiError(c, err)
			return
		}
		if target.Client, err = service.GetHttpClientWithProxy(req.Proxy); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	target.Header = GetClaudeAuthHeader(key)
	target.Header.Set("Authorization", "Bearer "+key)
	target.Secrets = append(target.Secrets, key)
	// Without a name, the probe asks the endpoint for its models.
	if len(target.Models) > 0 {
		target.Model = target.Models[0]
	}
	streamQualityTest(c, target)
}

// DecodeThinkingSignature reads pasted thinking signatures without sending them
// anywhere.
func DecodeThinkingSignature(c *gin.Context) {
	var req struct {
		Text string `json:"text"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPastedSignatureBytes)
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	common.ApiSuccess(c, claudeprobe.DecodeSignatures(req.Text))
}

// claudeMessagesURL accepts a base URL with or without its /v1/messages path.
func claudeMessagesURL(baseURL string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/messages"), "/v1")
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.RawQuery != "" {
		return "", common.NewMessage("Enter a base URL such as https://api.anthropic.com")
	}
	return base + "/v1/messages", nil
}

// withoutRedirects keeps a key from following a redirect to another host.
func withoutRedirects(client *http.Client) *http.Client {
	fixed := *client
	fixed.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &fixed
}

func streamQualityTest(c *gin.Context, target claudeprobe.Target) {
	target.Client = withoutRedirects(target.Client)
	target.RetryDelay = 2 * time.Second

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	events := make(chan claudeprobe.Event)
	gopool.Go(func() {
		defer close(events)
		claudeprobe.Run(ctx, target, func(event claudeprobe.Event) {
			select {
			case events <- event:
			case <-ctx.Done():
			}
		})
	})

	ping := time.NewTicker(qualityPingInterval)
	defer ping.Stop()
	for {
		line := ": ping\n\n"
		select {
		case event, ok := <-events:
			if !ok {
				return
			}
			data, err := common.Marshal(event)
			if err != nil {
				common.SysError(common.LogText("failed to encode a quality test event: %s", err.Error()))
				return
			}
			// A reply can quote the key in any field that is shown.
			line = fmt.Sprintf("data: %s\n\n", target.Mask(string(data)))
		case <-ping.C:
		case <-ctx.Done():
			return
		}
		if _, err := c.Writer.WriteString(line); err != nil {
			return
		}
		c.Writer.Flush()
	}
}
