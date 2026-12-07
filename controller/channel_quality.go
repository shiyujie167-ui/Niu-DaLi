package controller

import (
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
	"github.com/QuantumNous/new-api/service/claudeprobe"
	"github.com/QuantumNous/new-api/setting/reasoning"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
)

// qualityPingInterval keeps proxies from closing the stream during a slow probe.
const qualityPingInterval = 15 * time.Second

// TestChannelQuality probes a saved Claude channel and streams the results.
func TestChannelQuality(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		Model     string `json:"model"`
		Full      bool   `json:"full"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChannelID <= 0 || strings.TrimSpace(req.Model) == "" {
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
	var upstreamModels []string
	for _, name := range append([]string{strings.TrimSpace(req.Model)}, channel.GetModels()...) {
		if !strings.Contains(strings.ToLower(name), "claude") && len(upstreamModels) > 0 {
			continue
		}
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

	streamQualityTest(c, claudeprobe.Target{
		Client: client, Endpoint: endpoint, Header: headers, Secret: key,
		Model: upstreamModels[0], Models: upstreamModels, Full: req.Full,
	})
}

// TestCustomEndpointQuality probes an endpoint that is not saved as a channel.
// The results quote its replies, so the request goes through the SSRF-protected
// client.
func TestCustomEndpointQuality(c *gin.Context) {
	var req struct {
		BaseURL string `json:"base_url"`
		Key     string `json:"key"`
		Model   string `json:"model"`
		Full    bool   `json:"full"`
	}
	err := c.ShouldBindJSON(&req)
	key, modelName := strings.TrimSpace(req.Key), strings.TrimSpace(req.Model)
	if err != nil || key == "" || modelName == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	endpoint, err := claudeMessagesURL(req.BaseURL)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := service.ValidateSSRFProtectedFetchURL(endpoint); err != nil {
		common.ApiError(c, err)
		return
	}
	headers := GetClaudeAuthHeader(key)
	headers.Set("Authorization", "Bearer "+key)
	streamQualityTest(c, claudeprobe.Target{
		Client: service.GetSSRFProtectedHTTPClient(), Endpoint: endpoint, Header: headers, Secret: key,
		Model: modelName, Models: []string{modelName}, Full: req.Full,
	})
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

func streamQualityTest(c *gin.Context, target claudeprobe.Target) {
	// The key must not follow a redirect to another host.
	client := *target.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	target.Client = &client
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
			line = fmt.Sprintf("data: %s\n\n", data)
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
