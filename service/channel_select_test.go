package service

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPinnedTaskPluginChannelTypesUsesPinnedGenerationIndex(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("legacy-select", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "legacy-select")
	assert.Equal(t, []int{constant.ChannelTypeKling}, types)
	assert.Equal(t, []string{"legacy-select"}, keys)
	types, keys = pinnedTaskPluginIdentities(c, "another-plugin")
	assert.Empty(t, types)
	assert.Empty(t, keys)
	types, keys = pinnedTaskPluginIdentities(nil, "legacy-select")
	assert.Empty(t, types)
	assert.Empty(t, keys)
}

func TestPinnedTaskPluginChannelTypesLeavesGenericChannelsKeyed(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectTaskPluginSource("generic-select", constant.ChannelTypeTaskPlugin), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "generic-select")
	assert.Empty(t, types)
	assert.Equal(t, []string{"generic-select"}, keys)
}

func TestPinnedTaskPluginChannelTypesIncludesSharedEndpointProviders(t *testing.T) {
	registry := jsplugin.NewRegistry()
	_, err := registry.Register(channelSelectEndpointPluginSource("gemini-select", constant.ChannelTypeGemini), jsplugin.Options{})
	require.NoError(t, err)
	_, err = registry.Register(channelSelectEndpointPluginSource("vertex-select", constant.ChannelTypeVertexAi), jsplugin.Options{})
	require.NoError(t, err)
	candidates := registry.Generation().LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
	})
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
		Protocol:   candidates[0].Protocol,
		Operation:  candidates[0].Operation,
		Model:      "task-model",
		Candidates: candidates,
	})

	AppendTaskPluginIdentityFilter(c, candidates[0].Plugin.Meta.Key)
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, []int{constant.ChannelTypeGemini, constant.ChannelTypeVertexAi}, filters[0].TaskPluginChannelTypes)
	assert.Equal(t, []string{"gemini-select", "vertex-select"}, filters[0].TaskPluginKeys)
}

func channelSelectTaskPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectEndpointPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  %s
  models: ["task-model"],
  fetchMode: "per_task",
  protocols: [{name: "openai_responses", supports: ["stream", "sync", "background"]}],
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
export const protocols = {openai_responses: {
  decodeRequest: function(ctx) { return {kind: "submit", model: "task-model", requestBody: ctx.body.value}; },
  renderEvents: function() { return {events: [], state: null, done: false}; },
  renderFinal: function() { return {output: []}; },
}};
`, key, key, channelSelectChannelTypesField(channelType))
}

func channelSelectChannelTypesField(channelType int) string {
	if channelType <= 0 || channelType == constant.ChannelTypeTaskPlugin {
		return ""
	}
	return fmt.Sprintf("channelTypes: [%d],", channelType)
}

func TestPinnedTaskPluginChannelTypesIncludesCompatibleTypes(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(channelSelectCompatiblePluginSource("sora-select", constant.ChannelTypeSora, constant.ChannelTypeOpenAI), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	types, keys := pinnedTaskPluginIdentities(c, "sora-select")
	assert.Equal(t, []int{constant.ChannelTypeSora, constant.ChannelTypeOpenAI}, types)
	assert.Equal(t, []string{"sora-select"}, keys)
}

func channelSelectCompatiblePluginSource(key string, channelType, compatibleType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  channelTypes: [%d, %d],
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelType, compatibleType)
}

func TestSharedType61IdentityFilterContainsAllCandidateKeys(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"alpha", "beta"} {
		_, err := registry.Register(channelSelectEndpointPluginSource(key, 0), jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Candidates: candidates})
	AppendTaskPluginIdentityFilter(c, "alpha")
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, "alpha", filters[0].TaskPluginKey)
	assert.Equal(t, []string{"alpha", "beta"}, filters[0].TaskPluginKeys)
	assert.Empty(t, filters[0].TaskPluginChannelTypes)
}

func TestSharedNativeRouteIdentityFilterContainsAllCandidateKeys(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"route-alpha", "route-beta"} {
		_, err := registry.Register(fmt.Sprintf(`
export const meta = {apiVersion: 1, key: %q, name: %q, version: "1.0.0", author: {name: "Test"}, models: ["task-model"], fetchMode: "per_task",
	routes: [{method: "POST", path: "/probe/v1/jobs", type: "submit", decode: "decode", render: "render"}]};
export const native = {decode() { return {}; }, render() { return {}; }};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`, key, key), jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupDeclaredRoutes("POST", "/probe/v1/jobs")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedRoute, jsplugin.PinnedRoute{Generation: generation, Plugin: candidates[0].Plugin, Route: candidates[0].Route, Candidates: candidates})
	AppendTaskPluginIdentityFilter(c, "route-alpha")
	filters := GetChannelConstraints(c).Filters
	require.Len(t, filters, 1)
	assert.Equal(t, "route-alpha", filters[0].TaskPluginKey)
	assert.Equal(t, []string{"route-alpha", "route-beta"}, filters[0].TaskPluginKeys)
}

func TestWebSearchChannelSendsSearchesToTheNamedChannel(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	const modelName = "claude-haiku-5-5"
	createChannel := func(id, status int, models, settings string) {
		require.NoError(t, db.Create(&model.Channel{
			Id: id, Type: constant.ChannelTypeAnthropic, Key: fmt.Sprintf("key-%d", id), Status: status,
			Name: fmt.Sprintf("channel-%d", id), Models: models, Group: "default", OtherSettings: settings,
		}).Error)
		require.NoError(t, db.Create(&model.Ability{Group: "default", Model: models, ChannelId: id, Enabled: status == common.ChannelStatusEnabled}).Error)
	}
	createChannel(3101, common.ChannelStatusEnabled, modelName, `{"web_search_channel_id":3102}`)
	createChannel(3102, common.ChannelStatusEnabled, modelName, "")
	createChannel(3103, common.ChannelStatusEnabled, modelName, `{"web_search_channel_id":3104}`)
	createChannel(3104, common.ChannelStatusManuallyDisabled, modelName, "")
	createChannel(3105, common.ChannelStatusEnabled, modelName, `{"web_search_channel_id":3106}`)
	createChannel(3106, common.ChannelStatusEnabled, "claude-opus-5-5", "")
	createChannel(130, common.ChannelStatusEnabled, modelName, `{"web_search_channel_id":3102}`)
	model.InitChannelCache()

	const search = `{"model":"claude-haiku-5-5","tools":[{"type":"web_search_20250305","name":"web_search"}],"messages":[{"role":"user","content":"hi"}]}`
	const fetch = `{"tools":[{"type":"web_fetch_20250910","name":"web_fetch"}]}`
	tests := []struct {
		name     string
		selected int
		body     string
		want     int
	}{
		{"Claude web search", 3101, search, 3102},
		{"Claude web fetch", 3101, fetch, 3102},
		{"chat completions web search", 3101, `{"web_search_options":{},"messages":[]}`, 3102},
		{"tool named after search but not a search tool", 3101, `{"tools":[{"name":"web_search","input_schema":{}}],"messages":[{"role":"user","content":"web_search"}]}`, 3101},
		{"request without tools", 3101, `{"messages":[{"role":"user","content":"hi"}]}`, 3101},
		{"channel without a web search channel", 3102, search, 3102},
		{"disabled web search channel", 3103, search, 3103},
		{"web search channel without the model", 3105, search, 3105},
		{"Bedrock-only search ignores a configured target", 130, search, 130},
		{"Bedrock-only fetch ignores a configured target", 130, fetch, 130},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(tt.body))
			defer common.CleanupBodyStorage(ctx)
			selected, err := model.CacheGetChannel(tt.selected)
			require.NoError(t, err)

			assert.Equal(t, tt.want, WebSearchChannel(ctx, selected, modelName).Id)
		})
	}
}

func TestWebSearchChannelBedrockOnlyRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel int
		body    string
		retry   bool
	}{
		{"streaming search", 130, `{"stream":true,"tools":[{"type":"web_search_20260209","name":"web_search"}]}`, false},
		{"fetch after a custom tool", 130, `{"tools":[{"name":"lookup"},{"type":"web_fetch_20250910","name":"web_fetch"}]}`, false},
		{"chat search", 130, `{"web_search_options":{}}`, false},
		{"JSON escaped tool type", 130, `{"tools":[{"type":"web\u005fsearch"}]}`, false},
		{"ordinary request", 130, `{"web_search_options":null,"messages":[{"role":"user","content":"web_search"}]}`, true},
		{"client tool", 130, `{"tools":[{"name":"web_search","input_schema":{"type":"object"}}]}`, true},
		{"other channel", 3102, `{"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(tc.body))
			defer common.CleanupBodyStorage(ctx)
			channel := WebSearchChannel(ctx, &model.Channel{Id: tc.channel}, "claude-sonnet-5")
			require.Equal(t, tc.channel, channel.Id)
			common.SetContextKey(ctx, constant.ContextKeyChannelId, channel.Id)
			// A plain 400 already stops by default. Exercise a response the
			// normal retry policy would otherwise send to a different channel.
			upstreamErr := types.NewOpenAIError(errors.New("upstream busy"), types.ErrorCodeBadResponseStatusCode, http.StatusTooManyRequests)
			assert.Equal(t, tc.retry, ShouldRetryRelayError(ctx, upstreamErr, 1))
		})
	}
}

func TestClaudeComputerToolsetUpstream(t *testing.T) {
	db := setupChannelSelectAutoGroupsTest(t)
	const haiku, opus = "claude-haiku-5-5", "claude-opus-4-8"
	const native = `{"type":"computer_toolset_20260801","configs":{"zoom":{"enabled":true}}}`
	for _, ch := range []model.Channel{
		{Id: 201, Models: haiku, Type: constant.ChannelTypeSub2API},
		{Id: 202, Models: opus, Type: constant.ChannelTypeAnthropic},
		{Id: 203, Models: opus, Type: constant.ChannelTypeAnthropic, Status: common.ChannelStatusManuallyDisabled},
		{Id: 204, Models: opus, Type: constant.ChannelTypeOpenRouter},
		{Id: 205, Models: opus, Type: constant.ChannelTypeAnthropic, HeaderOverride: common.GetPointer(`{"*":true}`)},
		{Id: 206, Models: opus, Type: constant.ChannelTypeAnthropic, BaseURL: common.GetPointer("http://plain.example")},
	} {
		ch.Key = fmt.Sprintf("fake-%d", ch.Id)
		ch.Group = "other"
		if ch.BaseURL == nil {
			ch.BaseURL = common.GetPointer(fmt.Sprintf("https://upstream-%d.example", ch.Id))
		}
		require.NoError(t, db.Create(&ch).Error)
		require.NoError(t, db.Create(&model.Ability{Group: ch.Group, Model: ch.Models, ChannelId: ch.Id, Enabled: ch.Status == common.ChannelStatusEnabled}).Error)
	}
	model.InitChannelCache()
	for _, tc := range []struct {
		name   string
		source int
		model  string
		tool   string
		target int
		pinned bool
		want   int
	}{
		{"Haiku", 177, haiku, native, 201, false, 201},
		{"Opus zoom disabled", 177, opus, `{"type":"computer_toolset_20260801","configs":{"zoom":{"enabled":false}}}`, 202, false, 202},
		{"other channel", 178, haiku, native, 201, false, 0},
		{"not configured", 177, haiku, native, 0, false, 0},
		{"unverified model", 177, "claude-opus-5-5", native, 202, false, 0},
		{"prompt only", 177, haiku, "", 201, false, 0},
		{"custom tool", 177, haiku, `{"name":"computer_toolset_20260801","input_schema":{"type":"object"}}`, 201, false, 0},
		{"legacy computer", 177, opus, `{"type":"computer_20251124"}`, 202, false, 0},
		{"admin pin", 177, opus, native, 202, true, 0},
		{"wrong model", 177, haiku, native, 202, false, 0},
		{"disabled", 177, opus, native, 203, false, 0},
		{"wrong protocol", 177, opus, native, 204, false, 0},
		{"header override", 177, opus, native, 205, false, 0},
		{"insecure endpoint", 177, opus, native, 206, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"computer_toolset_20260801"}],"tools":[%s]}`, tc.model, tc.tool)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			if tc.pinned {
				GetChannelConstraints(c).AddPin(dto.ChannelPin{Source: dto.PinSourceToken, ChannelId: tc.source})
			}
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{
				ChannelId: tc.source, ChannelType: constant.ChannelTypeAnthropic, UpstreamModelName: tc.model,
				ChannelBaseUrl: "https://source.example", ApiKey: "source-test",
			}, OriginModelName: tc.model, UsingGroup: "source-group", RelayFormat: types.RelayFormatClaude}
			info.ChannelOtherSettings.ClaudeSignatureCheck = true
			if tc.target != 0 {
				info.ChannelOtherSettings.ClaudeComputerToolsetChannels = map[string]int{tc.model: tc.target}
			}
			RouteClaudeComputerToolset(c, info, []byte(body))
			assert.Equal(t, tc.source, info.ChannelId)
			assert.Equal(t, "source-group", info.UsingGroup)
			assert.True(t, info.ChannelOtherSettings.ClaudeSignatureCheck)
			if tc.want == 0 {
				assert.Equal(t, "https://source.example", info.ChannelBaseUrl)
				assert.Equal(t, "source-test", info.ApiKey)
				assert.Empty(t, RequestPolicy(c).Events())
				return
			}
			assert.Equal(t, fmt.Sprintf("https://upstream-%d.example", tc.want), info.ChannelBaseUrl)
			assert.Equal(t, fmt.Sprintf("fake-%d", tc.want), info.ApiKey)
			assert.Equal(t, info.ChannelBaseUrl, common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl))
			events := RequestPolicy(c).Events()
			require.Len(t, events, 1)
			assert.Equal(t, tc.want, events[0].ChannelID)
			assert.Equal(t, "computer_toolset", events[0].Decision.Reason)
			busy := types.NewOpenAIError(errors.New("busy"), types.ErrorCodeBadResponseStatusCode, http.StatusServiceUnavailable)
			assert.False(t, ShouldRetryRelayError(c, busy, 2))
		})
	}
}
