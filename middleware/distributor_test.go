package middleware

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type streamedBodyStorage struct {
	common.BodyStorage
}

func (streamedBodyStorage) Bytes() ([]byte, error) {
	return nil, errors.New("disk body must be read through readers")
}

func TestJSONModelRoutingUsesReadersForDiskBodies(t *testing.T) {
	previous := common.GetDiskCacheConfig()
	t.Cleanup(func() { common.SetDiskCacheConfig(previous) })
	large := strings.Repeat("image-data", 32<<10)
	prefix := `{"model":"model-a",`
	acrossRead := prefix + strings.Repeat(" ", (64<<10)-len(prefix)-3) + `"\u006d\u006f\u0064\u0065\u006c":"model-b"}`
	for _, disk := range []bool{false, true} {
		storageName := "memory"
		if disk {
			storageName = "file"
		}
		t.Run(storageName, func(t *testing.T) {
			common.SetDiskCacheConfig(common.DiskCacheConfig{Enabled: disk, ThresholdMB: 0, MaxSizeMB: 16, Path: t.TempDir()})
			for _, tt := range []struct {
				name, body, model, group, wantError string
			}{
				{"large body", `{"model":"model-a","group":"g","stream":true,"background":false,"input":"` + large + `"}`, "model-a", "g", ""},
				{"fields after payload", `{"input":"` + large + `","model":"model-a","group":"g"}`, "model-a", "g", ""},
				{"escaped model key", `{"\u006d\u006f\u0064\u0065\u006c":"model-a"}`, "model-a", "", ""},
				{"nested models", `{"model":"model-a","nested":[{"model":"x"},{"model":"y"}],"text":"\"model\":false"}`, "model-a", "", ""},
				{"long unrelated key", `{"` + large + `":"x","model":"model-a"}`, "model-a", "", ""},
				{"duplicate model", `{"model":"model-a","model":"model-b"}`, "", "", "model must be provided once"},
				{"duplicate key across reads", acrossRead, "", "", "model must be provided once"},
				{"wrong model type", `{"model":false}`, "", "", "field model must be a string"},
				{"wrong group type", `{"model":"model-a","group":[]}`, "", "", "field group must be a string"},
				{"trailing JSON", `{"model":"model-a"} {}`, "", "", "invalid JSON request body"},
				{"truncated payload", `{"model":"model-a","input":"` + large, "", "", "invalid JSON request body"},
			} {
				t.Run(tt.name, func(t *testing.T) {
					storage, err := common.CreateBodyStorage([]byte(tt.body))
					require.NoError(t, err)
					t.Cleanup(func() { require.NoError(t, storage.Close()) })
					require.Equal(t, disk, storage.IsDisk())
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tt.body))
					c.Request.Header.Set("Content-Type", "application/json")
					if disk {
						c.Set(common.KeyBodyStorage, streamedBodyStorage{storage})
					} else {
						c.Set(common.KeyBodyStorage, storage)
					}
					request, err := getModelFromJSONBody(c)
					if tt.wantError != "" {
						require.EqualError(t, err, tt.wantError)
						return
					}
					require.NoError(t, err)
					assert.Equal(t, tt.model, request.Model)
					assert.Equal(t, tt.group, request.Group)
					if tt.name == "large body" {
						stream, background := jsonBodyBoolFlags(c)
						assert.True(t, stream)
						assert.False(t, background)
					}
					var decoded ModelRequest
					require.NoError(t, common.UnmarshalBodyReusableNoCopy(c, &decoded))
					assert.Equal(t, *request, decoded)
					replayed, err := io.ReadAll(c.Request.Body)
					require.NoError(t, err)
					assert.Equal(t, tt.body, string(replayed))
				})
			}
		})
	}
}

func TestChannelMatchesExpectedTaskPluginUsesGenericChannelSetting(t *testing.T) {
	channel := &model.Channel{Type: constant.ChannelTypeTaskPlugin}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "generic-alpha"})

	assert.True(t, channelMatchesExpectedTaskPlugin(nil, channel, "generic-alpha"))
	assert.False(t, channelMatchesExpectedTaskPlugin(nil, channel, "generic-beta"))
	assert.False(t, channelMatchesExpectedTaskPlugin(nil, channel, ""))
}

func TestChannelMatchesExpectedTaskPluginUsesPinnedLegacyIndex(t *testing.T) {
	registry := jsplugin.NewRegistry()
	alpha, err := registry.Register(distributorTaskPluginSource("legacy-alpha", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)
	pinnedGeneration := registry.Generation()

	require.NoError(t, registry.Unregister("legacy-alpha"))
	_, err = registry.Register(distributorTaskPluginSource("legacy-beta", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: pinnedGeneration,
		Plugin:     alpha,
	})
	channel := &model.Channel{Type: constant.ChannelTypeKling}

	assert.True(t, channelMatchesExpectedTaskPlugin(c, channel, "legacy-alpha"))
	assert.False(t, channelMatchesExpectedTaskPlugin(c, channel, "legacy-beta"))
	assert.False(t, channelMatchesExpectedTaskPlugin(c, &model.Channel{Type: constant.ChannelTypeJimeng}, "legacy-alpha"))
}

// Two plugins may declare one built-in channel type, each with its own
// models: a channel of the type serves the plugin of the requested model, and
// when both declare it the first in key order runs.
func TestSharedChannelTypeServesEachDeclaringPlugin(t *testing.T) {
	registry := jsplugin.NewRegistry()
	_, err := registry.Register(distributorEndpointPluginSourceWithModels("zhipu-video", constant.ChannelTypeZhipu_v4, "glm-video", "glm-shared"), jsplugin.Options{})
	require.NoError(t, err)
	_, err = registry.Register(distributorEndpointPluginSourceWithModels("zhipu-image", constant.ChannelTypeZhipu_v4, "glm-image", "glm-shared"), jsplugin.Options{})
	require.NoError(t, err)
	generation := registry.Generation()
	require.Empty(t, registry.RoutingErrors())
	channel := &model.Channel{Id: 1, Type: constant.ChannelTypeZhipu_v4}

	for _, testCase := range []struct{ model, plugin string }{
		{model: "glm-video", plugin: "zhipu-video"},
		{model: "glm-image", plugin: "zhipu-image"},
		{model: "glm-shared", plugin: "zhipu-image"},
	} {
		t.Run(testCase.model, func(t *testing.T) {
			candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", testCase.model)
			require.NotEmpty(t, candidates)
			c, _ := gin.CreateTestContext(nil)
			c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: candidates[len(candidates)-1].Plugin})
			c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
				Generation: generation,
				Plugin:     candidates[len(candidates)-1].Plugin,
				Protocol:   candidates[len(candidates)-1].Protocol,
				Operation:  candidates[len(candidates)-1].Operation,
				Model:      testCase.model,
				Candidates: candidates,
			})
			expected := candidates[len(candidates)-1].Plugin.Meta.Key
			c.Set("expected_task_plugin_key", expected)

			assert.True(t, channelMatchesExpectedTaskPlugin(c, channel, expected))
			require.Nil(t, SetupContextForSelectedChannel(c, channel, testCase.model))
			value, exists := c.Get(jsplugin.ContextKeyPinnedEndpoint)
			require.True(t, exists)
			assert.Equal(t, testCase.plugin, value.(jsplugin.PinnedEndpoint).Plugin.Meta.Key)
		})
	}
}

func TestChannelMatchesExpectedTaskPluginRejectsUnindexedLegacyChannel(t *testing.T) {
	registry := jsplugin.NewRegistry()
	plugin, err := registry.Register(distributorTaskPluginSource("legacy-alpha", constant.ChannelTypeKling), jsplugin.Options{})
	require.NoError(t, err)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{
		Generation: registry.Generation(),
		Plugin:     plugin,
	})

	assert.False(t, channelMatchesExpectedTaskPlugin(c, &model.Channel{Type: constant.ChannelTypeJimeng}, "legacy-alpha"))
	assert.False(t, channelMatchesExpectedTaskPlugin(c, &model.Channel{Type: 0}, "legacy-alpha"))
	assert.True(t, channelMatchesExpectedTaskPlugin(c, &model.Channel{Type: constant.ChannelTypeJimeng}, ""))
	assert.False(t, channelMatchesExpectedTaskPlugin(nil, &model.Channel{Type: constant.ChannelTypeKling}, "legacy-alpha"))

	c.Set("expected_task_plugin_key", "legacy-alpha")
	setupErr := SetupContextForSelectedChannel(c, &model.Channel{Type: constant.ChannelTypeJimeng}, "task-model")
	require.NotNil(t, setupErr)
	assert.Contains(t, setupErr.Error(), "does not match")
}

func TestSharedEndpointRebindsToSelectedLegacyProvider(t *testing.T) {
	registry := jsplugin.NewRegistry()
	_, err := registry.Register(distributorEndpointPluginSource("gemini-shared", constant.ChannelTypeGemini), jsplugin.Options{})
	require.NoError(t, err)
	_, err = registry.Register(distributorEndpointPluginSource("vertex-shared", constant.ChannelTypeVertexAi), jsplugin.Options{})
	require.NoError(t, err)
	candidates := registry.Generation().LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)

	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: registry.Generation(), Plugin: candidates[0].Plugin})
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
		Generation: registry.Generation(),
		Plugin:     candidates[0].Plugin,
		Protocol:   candidates[0].Protocol,
		Operation:  candidates[0].Operation,
		Model:      "task-model",
		Candidates: candidates,
	})
	c.Set("expected_task_plugin_key", candidates[0].Plugin.Meta.Key)

	geminiChannel := &model.Channel{Id: 1, Type: constant.ChannelTypeGemini}
	vertexChannel := &model.Channel{Id: 2, Type: constant.ChannelTypeVertexAi}
	assert.True(t, channelMatchesExpectedTaskPlugin(c, geminiChannel, candidates[0].Plugin.Meta.Key))
	assert.True(t, channelMatchesExpectedTaskPlugin(c, vertexChannel, candidates[0].Plugin.Meta.Key))
	assert.False(t, channelMatchesExpectedTaskPlugin(c, &model.Channel{Type: constant.ChannelTypeKling}, candidates[0].Plugin.Meta.Key))

	require.Nil(t, SetupContextForSelectedChannel(c, vertexChannel, "task-model"))
	pinnedValue, exists := c.Get(jsplugin.ContextKeyPinnedEndpoint)
	require.True(t, exists)
	pinned, ok := pinnedValue.(jsplugin.PinnedEndpoint)
	require.True(t, ok)
	assert.Equal(t, "vertex-shared", pinned.Plugin.Meta.Key)
	assert.Equal(t, "vertex-shared", c.GetString("expected_task_plugin_key"))
	assert.Equal(t, "vertex-shared", c.GetString("task_plugin_key"))
	assert.True(t, channelMatchesExpectedTaskPlugin(c, geminiChannel, "vertex-shared"), "a retry may select another declared provider")
}

func distributorTaskPluginSource(key string, channelType int) string {
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  channelTypes: [%d],
  models: ["task-model"],
  fetchMode: "per_task",
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
`, key, key, channelType)
}

func distributorEndpointPluginSource(key string, channelType int) string {
	return distributorEndpointPluginSourceWithModels(key, channelType, "task-model")
}

func distributorEndpointPluginSourceWithModels(key string, channelType int, models ...string) string {
	encoded, _ := common.Marshal(models)
	return fmt.Sprintf(`
export const meta = {
  apiVersion: 1,
  key: %q,
  name: %q,
  version: "1.0.0",
  author: {name: "Test"},
  channelTypes: [%d],
  models: %s,
  fetchMode: "per_task",
  protocols: [{name: "openai_responses", supports: ["stream", "sync", "background"]}],
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {taskId: "task"}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {status: "SUCCESS"}; }
export const protocols = {openai_responses: {
  decodeRequest: function(ctx) { return {kind: "submit", model: ctx.model, requestBody: ctx.body.value}; },
  renderEvents: function() { return {events: [], state: null, done: false}; },
  renderFinal: function() { return {output: []}; },
}};
`, key, key, channelType, encoded)
}

func TestTokenModelLimitAllowsLegacyAliasAndModifierVariant(t *testing.T) {
	aliasOnly := map[string]bool{"claude-3-7-sonnet-thinking": true}
	assert.True(t, TokenModelLimitAllows(aliasOnly, "claude-3-7-sonnet-thinking"))
	assert.False(t, TokenModelLimitAllows(aliasOnly, "claude-3-7-sonnet"))

	baseOnly := map[string]bool{"claude-3-7-sonnet": true}
	assert.True(t, TokenModelLimitAllows(baseOnly, "claude-3-7-sonnet@thinking:on"))
	assert.True(t, TokenModelLimitAllows(baseOnly, "claude-3-7-sonnet-thinking"))

	wildcard := map[string]bool{"gemini-2.5-flash-thinking-*": true}
	assert.True(t, TokenModelLimitAllows(wildcard, "gemini-2.5-flash-thinking-8192"))
}

// /v1/tools/search and /v1/tools/fetch always route and bill by the DeepSeek
// routing names. A model named in the body is ignored: a chat model there
// would price the call at zero tokens.
func TestGetModelRequestAssignsDeepSeekToolRoutingNames(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct{ path, body, want string }{
		{"/v1/tools/search", `{"query":"deepseek","count":3}`, constant.DeepSeekSearchModel},
		{"/v1/tools/fetch", `{"url":"https://example.com/"}`, constant.DeepSeekFetchModel},
		{"/v1/tools/search", `{"query":"deepseek","model":"deepseek-flash"}`, constant.DeepSeekSearchModel},
		{"/v1/tools/fetch", `{"url":"https://example.com/","model":"deepseek-v4-pro"}`, constant.DeepSeekFetchModel},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		c.Request.Header.Set("Content-Type", "application/json")
		modelRequest, shouldSelectChannel, err := getModelRequest(c)
		require.NoError(t, err, tc.body)
		assert.True(t, shouldSelectChannel, tc.body)
		assert.Equal(t, tc.want, modelRequest.Model, tc.body)
	}
}

func TestTokenModelLimitAllowsExemptAtNameByFullName(t *testing.T) {
	settings := model_setting.GetGlobalSettings()
	original := append([]string(nil), settings.ThinkingModelBlacklist...)
	t.Cleanup(func() { settings.ThinkingModelBlacklist = original })
	settings.ThinkingModelBlacklist = append(original, "re:.*@sha256:.*")

	fullOnly := map[string]bool{"opaque@sha256:deadbeef": true}
	assert.True(t, TokenModelLimitAllows(fullOnly, "opaque@sha256:deadbeef"))

	baseOnly := map[string]bool{"opaque": true}
	assert.False(t, TokenModelLimitAllows(baseOnly, "opaque@sha256:deadbeef"))
}

func TestDistributeModelAvailability(t *testing.T) {
	require.NoError(t, i18n.Init())
	autoGroups := setting.AutoGroups2JsonString()
	usableGroups := setting.UserUsableGroups2JSONString()
	groupRatios := ratio_setting.GroupRatio2JSONString()
	t.Cleanup(func() {
		require.NoError(t, setting.UpdateAutoGroupsByJsonString(autoGroups))
		require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(usableGroups))
		require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(groupRatios))
	})
	require.NoError(t, setting.UpdateAutoGroupsByJsonString(`["default","vip"]`))
	require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP"}`))
	require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1}`))

	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := setupChannelRoutingTestDB(t, dialect)
			for _, channel := range []*model.Channel{
				{Group: "default", Models: "online", Status: common.ChannelStatusEnabled},
				{Group: "default", Models: "auto-paused", Status: common.ChannelStatusAutoDisabled},
				{Group: "vip", Models: "deepseek-flash", Status: common.ChannelStatusManuallyDisabled},
				{Group: "private", Models: "private-only", Status: common.ChannelStatusEnabled},
			} {
				channel.Type = constant.ChannelTypeOpenAI
				channel.Key = "routing-test"
				require.NoError(t, db.Create(channel).Error)
				require.NoError(t, channel.AddAbilities(db))
			}
			for _, cache := range []bool{false, true} {
				common.MemoryCacheEnabled = cache
				model.InitChannelCache()
				for _, tc := range []struct {
					name, group, model, path string
					tokenGroups              []string
					status                   int
					lookupFailure            bool
				}{
					{name: "unknown", group: "default", model: "unknown", status: http.StatusNotFound},
					{name: "other group only", path: "/v1/messages", group: "default", model: "private-only", status: http.StatusNotFound},
					{name: "manually disabled", path: "/v1/messages", group: "vip", model: "deepseek-flash", status: http.StatusServiceUnavailable},
					{name: "automatically disabled", group: "default", model: "auto-paused", status: http.StatusServiceUnavailable},
					{name: "normalized model in later auto group", group: "auto", model: "deepseek-flash@effort:max", status: http.StatusServiceUnavailable},
					{name: "restricted auto groups", group: "auto", tokenGroups: []string{"default"}, model: "deepseek-flash", status: http.StatusNotFound},
					{name: "enabled", group: "auto", model: "online", status: http.StatusNoContent},
					{name: "lookup error", group: "auto", model: "unknown", status: http.StatusServiceUnavailable, lookupFailure: true},
					{name: "healthy group after lookup error", group: "auto", tokenGroups: []string{"vip", "default"}, model: "online", status: http.StatusNoContent, lookupFailure: true},
				} {
					t.Run(fmt.Sprintf("cache=%t/%s", cache, tc.name), func(t *testing.T) {
						if tc.lookupFailure {
							failNext := true
							queries := db.Callback().Query()
							abilityTable := db.NamingStrategy.TableName("Ability")
							const callback = "test:fail_first_route_lookup"
							require.NoError(t, queries.Before("gorm:query").Register(callback, func(tx *gorm.DB) {
								if failNext && tx.Statement.Table == abilityTable {
									failNext = false
									tx.AddError(errors.New("channel lookup failed"))
								}
							}))
							t.Cleanup(func() {
								require.NoError(t, queries.Remove(callback))
								assert.Equal(t, cache && tc.status == http.StatusNoContent, failNext)
							})
						}
						path := common.GetStringIfEmpty(tc.path, "/v1/chat/completions")
						router := gin.New()
						router.POST(path, func(c *gin.Context) {
							common.SetContextKey(c, constant.ContextKeyUserId, 7)
							common.SetContextKey(c, constant.ContextKeyUsingGroup, tc.group)
							common.SetContextKey(c, constant.ContextKeyUserGroup, "default")
							if tc.tokenGroups != nil {
								common.SetContextKey(c, constant.ContextKeyTokenAutoGroups, tc.tokenGroups)
							}
						}, Distribute(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
						req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"model":%q}`, tc.model)))
						req.Header.Set("Content-Type", "application/json")
						req.Header.Set("Accept-Language", "en")
						w := httptest.NewRecorder()
						router.ServeHTTP(w, req)
						require.Equal(t, tc.status, w.Code, w.Body.String())
						if tc.status == http.StatusNotFound {
							if path == "/v1/messages" {
								// Native Claude Messages answers with Anthropic's
								// error envelope, which has no code field.
								assert.Contains(t, w.Body.String(), `"type":"not_found_error"`)
							} else {
								assert.Contains(t, w.Body.String(), `"code":"model_not_found"`)
							}
							assert.Contains(t, w.Body.String(), "Model "+tc.model+" is not configured for any group available to this request")
						}
					})
				}
			}
		})
	}
}

func TestDistributeHidesTaskPluginDetailsButLogsDiagnostics(t *testing.T) {
	require.NoError(t, i18n.Init())
	const group = "private-plugin-error-test-group"
	db := setupChannelRoutingTestDB(t, "sqlite")
	channel := &model.Channel{Type: constant.ChannelTypeKling, Group: group, Models: "task-model", Status: common.ChannelStatusManuallyDisabled}
	require.NoError(t, db.Create(channel).Error)
	require.NoError(t, channel.AddAbilities(db))
	common.MemoryCacheEnabled = true
	model.InitChannelCache()
	for _, locale := range []struct{ language, message string }{
		{"en", "No available channel for model task-model under group " + group + ": the model is claimed by a task plugin, which has no enabled channel serving it (distributor)"},
		{"zh-CN", "分组 " + group + " 下模型 task-model 无可用渠道：该模型由任务插件认领，但当前没有启用的渠道可服务此模型（distributor）"},
		{"zh-TW", "分組 " + group + " 下模型 task-model 無可用管道：該模型由任務插件認領，但目前沒有啟用的管道可服務此模型（distributor）"},
	} {
		for _, providerCount := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/%d_providers", locale.language, providerCount), func(t *testing.T) {
				registry := jsplugin.NewRegistry()
				keys := []string{"private-provider-alpha", "private-provider-beta"}[:providerCount]
				for index, key := range keys {
					_, err := registry.Register(distributorEndpointPluginSource(key, constant.ChannelTypeKling+index), jsplugin.Options{})
					require.NoError(t, err)
				}
				generation := registry.Generation()
				candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
				require.Len(t, candidates, providerCount)

				var logs bytes.Buffer
				common.LogWriterMu.Lock()
				previousWriter := gin.DefaultErrorWriter
				gin.DefaultErrorWriter = &logs
				common.LogWriterMu.Unlock()
				t.Cleanup(func() {
					common.LogWriterMu.Lock()
					gin.DefaultErrorWriter = previousWriter
					common.LogWriterMu.Unlock()
				})

				router := gin.New()
				router.POST("/v1/responses", RequestId(), func(c *gin.Context) {
					common.SetContextKey(c, constant.ContextKeyUserId, 7)
					common.SetContextKey(c, constant.ContextKeyUsingGroup, group)
					c.Set("resolved_task_model", "task-model")
					c.Set("expected_task_plugin_key", keys[0])
					c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: candidates[0].Plugin})
					if providerCount > 1 {
						c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{
							Generation: generation, Plugin: candidates[0].Plugin,
							Protocol: candidates[0].Protocol, Operation: candidates[0].Operation,
							Model: "task-model", Candidates: candidates,
						})
					}
				}, Distribute(), func(c *gin.Context) {
					t.Error("unavailable requests must stop before the relay handler")
					c.Status(http.StatusNoContent)
				})
				request := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				request.Header.Set("Accept-Language", locale.language)
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, request)

				require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
				requestID := recorder.Header().Get(common.RequestIdKey)
				require.NotEmpty(t, requestID)
				assert.JSONEq(t, fmt.Sprintf(`{"error":{"message":%q,"type":"new_api_error","code":"model_not_found"}}`,
					locale.message+" (request id: "+requestID+")"), recorder.Body.String())
				assert.NotContains(t, recorder.Body.String(), "disable or override")
				for _, key := range keys {
					assert.NotContains(t, recorder.Body.String(), key)
					assert.Contains(t, logs.String(), key)
				}
				assert.Contains(t, logs.String(), requestID)
				assert.Contains(t, logs.String(), `group="`+group+`"`)
				assert.Contains(t, logs.String(), `model="task-model"`)
				assert.Contains(t, logs.String(), "reason=no_eligible_channel")
			})
		}
	}
}

func TestNoAvailableChannelMessageWithoutPlugin(t *testing.T) {
	require.NoError(t, i18n.Init())
	plain, _ := gin.CreateTestContext(nil)
	plain.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	plain.Request.Header.Set("Accept-Language", "en")
	generic := noAvailableChannelMessage(plain, "default", "gpt-4o", i18n.MsgDistributorNoAvailableChannel)
	assert.NotContains(t, generic, "task plugin")
	assert.Contains(t, generic, "gpt-4o")
}

func TestSharedEndpointRebindsToSelectedType61Plugin(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"alpha", "beta"} {
		source := strings.Replace(distributorEndpointPluginSource(key, 0), "channelTypes: [0],", "", 1)
		_, err := registry.Register(source, jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)
	c, _ := gin.CreateTestContext(nil)
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: candidates[0].Plugin})
	c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: candidates[0].Plugin, Protocol: candidates[0].Protocol, Operation: candidates[0].Operation, Model: "task-model", Candidates: candidates})
	c.Set("expected_task_plugin_key", "alpha")
	channel := &model.Channel{Id: 2, Type: constant.ChannelTypeTaskPlugin}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "unrelated"})
	assert.False(t, channelMatchesExpectedTaskPlugin(c, channel, "alpha"))
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "beta"})
	require.Nil(t, SetupContextForSelectedChannel(c, channel, "task-model"))
	assert.Equal(t, "beta", c.GetString("task_plugin_key"))
	assert.Equal(t, "beta", c.GetString("expected_task_plugin_key"))
	assert.Equal(t, "beta", c.MustGet(jsplugin.ContextKeyPinnedEndpoint).(jsplugin.PinnedEndpoint).Plugin.Meta.Key)
}

// On a native path two plugins declare, the selected channel names the
// executing plugin, which takes over the route and the task identity.
func TestSharedNativeRouteRebindsToSelectedPlugin(t *testing.T) {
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
	c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: candidates[0].Plugin})
	c.Set(jsplugin.ContextKeyPinnedRoute, jsplugin.PinnedRoute{Generation: generation, Plugin: candidates[0].Plugin, Route: candidates[0].Route, Candidates: candidates})
	c.Set("expected_task_plugin_key", "route-alpha")
	channel := &model.Channel{Id: 3, Type: constant.ChannelTypeTaskPlugin}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "unrelated"})
	assert.False(t, channelMatchesExpectedTaskPlugin(c, channel, "route-alpha"))
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "route-beta"})

	require.Nil(t, SetupContextForSelectedChannel(c, channel, "task-model"))
	pinned := c.MustGet(jsplugin.ContextKeyPinnedRoute).(jsplugin.PinnedRoute)
	assert.Same(t, candidates[1].Plugin, pinned.Plugin)
	assert.Equal(t, candidates[1].Route, pinned.Route)
	assert.Same(t, candidates[1].Plugin, c.MustGet(jsplugin.ContextKeyPinnedPlugin).(jsplugin.PinnedPlugin).Plugin)
	for _, key := range []string{"expected_task_plugin_key", "task_plugin_key", "platform"} {
		assert.Equal(t, "route-beta", c.GetString(key), key)
	}
}

func TestChannelMatchesExpectedTaskPluginUsesNewAPIExtensions(t *testing.T) {
	channel := &model.Channel{Type: constant.ChannelTypeNewAPI}
	channel.SetSetting(dto.ChannelSettings{TaskPluginKey: "single", TaskExtendPluginKeys: []string{"ext-alpha", "ext-beta"}})

	assert.True(t, channelMatchesExpectedTaskPlugin(nil, channel, "ext-alpha"))
	assert.True(t, channelMatchesExpectedTaskPlugin(nil, channel, "single"), "the single key stays valid on a New API channel")
	assert.False(t, channelMatchesExpectedTaskPlugin(nil, channel, "ext-gamma"))
	assert.True(t, channelMatchesExpectedTaskPlugin(nil, channel, ""), "requests without a pinned plugin still use the gateway")
	assert.False(t, channelMatchesExpectedTaskPlugin(nil, &model.Channel{Type: constant.ChannelTypeNewAPI}, "ext-alpha"))
}

func TestSharedEndpointRebindsToBoundNewAPIExtension(t *testing.T) {
	registry := jsplugin.NewRegistry()
	for _, key := range []string{"alpha", "beta"} {
		source := strings.Replace(distributorEndpointPluginSource(key, 0), "channelTypes: [0],", "", 1)
		_, err := registry.Register(source, jsplugin.Options{})
		require.NoError(t, err)
	}
	generation := registry.Generation()
	candidates := generation.LookupEndpointCandidates("POST", "/v1/responses", "task-model")
	require.Len(t, candidates, 2)
	pin := func(expected string) *gin.Context {
		pinned := candidates[0]
		if candidates[1].Plugin.Meta.Key == expected {
			pinned = candidates[1]
		}
		c, _ := gin.CreateTestContext(nil)
		c.Set(jsplugin.ContextKeyPinnedPlugin, jsplugin.PinnedPlugin{Generation: generation, Plugin: pinned.Plugin})
		c.Set(jsplugin.ContextKeyPinnedEndpoint, jsplugin.PinnedEndpoint{Generation: generation, Plugin: pinned.Plugin, Protocol: pinned.Protocol, Operation: pinned.Operation, Model: "task-model", Candidates: candidates})
		c.Set("expected_task_plugin_key", expected)
		return c
	}

	channel := &model.Channel{Id: 3, Type: constant.ChannelTypeNewAPI}
	channel.SetSetting(dto.ChannelSettings{TaskExtendPluginKeys: []string{"unrelated"}})
	assert.False(t, channelMatchesExpectedTaskPlugin(pin("alpha"), channel, "alpha"))

	channel.SetSetting(dto.ChannelSettings{TaskExtendPluginKeys: []string{"beta"}})
	c := pin("alpha")
	require.Nil(t, SetupContextForSelectedChannel(c, channel, "task-model"))
	assert.Equal(t, "beta", c.GetString("task_plugin_key"), "the only bound candidate executes")
	assert.Equal(t, "beta", c.GetString("expected_task_plugin_key"))
	assert.Equal(t, "beta", c.MustGet(jsplugin.ContextKeyPinnedEndpoint).(jsplugin.PinnedEndpoint).Plugin.Meta.Key)

	channel.SetSetting(dto.ChannelSettings{TaskExtendPluginKeys: []string{"alpha", "beta"}})
	c = pin("beta")
	require.Nil(t, SetupContextForSelectedChannel(c, channel, "task-model"))
	assert.Equal(t, "alpha", c.GetString("task_plugin_key"), "the first bound candidate executes regardless of the earlier pin")
	assert.Equal(t, "alpha", c.MustGet(jsplugin.ContextKeyPinnedEndpoint).(jsplugin.PinnedEndpoint).Plugin.Meta.Key)
}

func TestSetupContextForSelectedChannelUsesPinnedMultiKeyIndex(t *testing.T) {
	channel := &model.Channel{
		Id:   3,
		Type: constant.ChannelTypeOpenAI,
		Key:  "sk-first\nsk-second\nsk-third",
		ChannelInfo: model.ChannelInfo{
			IsMultiKey:         true,
			MultiKeySize:       3,
			MultiKeyMode:       constant.MultiKeyModeSequential,
			MultiKeyStatusList: map[int]int{0: common.ChannelStatusAutoDisabled},
		},
	}
	tests := []struct {
		name      string
		pinned    *int
		wantKey   string
		wantIndex int
		wantErr   string
	}{
		{name: "without a pin the strategy skips the disabled first key", wantKey: "sk-second", wantIndex: 1},
		{name: "a pin selects a disabled key", pinned: lo.ToPtr(0), wantKey: "sk-first", wantIndex: 0},
		{name: "a pin overrides the sequential choice", pinned: lo.ToPtr(2), wantKey: "sk-third", wantIndex: 2},
		{name: "a pin past the last key is rejected", pinned: lo.ToPtr(3), wantErr: "key index 3 is out of range"},
		{name: "a negative pin is rejected", pinned: lo.ToPtr(-1), wantErr: "key index -1 is out of range"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			if tt.pinned != nil {
				common.SetContextKey(c, constant.ContextKeyChannelPinnedKeyIndex, *tt.pinned)
			}

			setupErr := SetupContextForSelectedChannel(c, channel, "gpt-4o")

			if tt.wantErr != "" {
				require.NotNil(t, setupErr)
				assert.Contains(t, setupErr.Error(), tt.wantErr)
				return
			}
			require.Nil(t, setupErr)
			assert.Equal(t, tt.wantKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey))
			assert.Equal(t, tt.wantIndex, common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex))
			assert.True(t, common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey))
		})
	}
}

func TestSetupContextForSelectedChannelRejectsPinOnSingleKeyChannel(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	common.SetContextKey(c, constant.ContextKeyChannelPinnedKeyIndex, 0)

	setupErr := SetupContextForSelectedChannel(c, &model.Channel{Id: 4, Type: constant.ChannelTypeOpenAI, Key: "sk-only"}, "gpt-4o")

	require.NotNil(t, setupErr)
	assert.Contains(t, setupErr.Error(), "not in multi-key mode")
}

func TestStrictClaudeDistribution(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupChannelRoutingTestDB(t, "sqlite")
	t.Setenv("CLAUDE_STRICT_GROUP", "dedicated")
	t.Setenv("CLAUDE_STRICT_PREWARM", "")
	t.Setenv("CLAUDE_STRICT_TOKEN_ID", "901")
	const m = "claude-opus-5"
	create := func(id int, group string, kind int) *model.Channel {
		ch := &model.Channel{Id: id, Group: group, Type: kind, Key: "fixture", Status: common.ChannelStatusEnabled, Models: m,
			BaseURL: lo.ToPtr("https://supplier.invalid/v1/")}
		require.NoError(t, db.Create(ch).Error)
		require.NoError(t, ch.AddAbilities(db))
		return ch
	}
	fixed := create(177, "dedicated,shared", constant.ChannelTypeAnthropic)
	require.NoError(t, db.Model(fixed).Update("settings", `{"claude_native_normalize":true,"claude_message_id_normalize":true,"web_search_channel_id":99999}`).Error)
	alternate := create(0, "dedicated", constant.ChannelTypeAnthropic)
	other := create(0, "ordinary", constant.ChannelTypeAnthropic)
	for _, cache := range []bool{false, true} {
		common.MemoryCacheEnabled = cache
		model.InitChannelCache()
		for _, tc := range []struct {
			name, group, path string
			id, status, want  int
			deny              bool
		}{
			{"fixed", "dedicated", "/v1/messages", fixed.Id, 204, fixed.Id, false},
			{"count", "dedicated", "/v1/messages/count_tokens", fixed.Id, 204, fixed.Id, false},
			{"another eligible channel", "dedicated", "/v1/messages", alternate.Id, 503, 0, false},
			{"count on another channel", "dedicated", "/v1/messages/count_tokens", alternate.Id, 503, 0, false},
			{"missing", "dedicated", "/v1/messages", 99999, 503, 0, false},
			{"wrong group", "dedicated", "/v1/messages", other.Id, 503, 0, false},
			{"wrong path", "dedicated", "/v1/chat/completions", fixed.Id, 400, 0, false},
			{"token denied", "dedicated", "/v1/messages", fixed.Id, 403, 0, true},
			{"unaffected", "ordinary", "/v1/messages", fixed.Id, 204, other.Id, false},
		} {
			t.Run(fmt.Sprintf("%s/cache=%v", tc.name, cache), func(t *testing.T) {
				t.Setenv("CLAUDE_STRICT_CHANNEL_ID", fmt.Sprint(tc.id))
				router := gin.New()
				router.POST(tc.path, func(c *gin.Context) {
					common.SetContextKey(c, constant.ContextKeyUserId, 7)
					common.SetContextKey(c, constant.ContextKeyUsingGroup, tc.group)
					common.SetContextKey(c, constant.ContextKeyTokenGroup, tc.group)
					common.SetContextKey(c, constant.ContextKeyTokenId, 901)
					common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, tc.deny)
				}, Distribute(), func(c *gin.Context) {
					assert.Equal(t, tc.want, c.GetInt("channel_id"))
					settings, ok := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
					require.True(t, ok)
					assert.Equal(t, tc.group == "dedicated", settings.PassThroughBodyEnabled)
					if tc.group == "dedicated" {
						other, ok := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
						require.True(t, ok)
						assert.False(t, other.ClaudeNativeNormalize || other.ClaudeMessageIDNormalize)
						original, err := model.CacheGetChannel(fixed.Id)
						require.NoError(t, err)
						assert.True(t, original.GetOtherSettings().ClaudeNativeNormalize)
						assert.False(t, original.GetSetting().PassThroughBodyEnabled)
						assert.Equal(t, "https://supplier.invalid", common.GetContextKeyString(c, constant.ContextKeyChannelBaseUrl))
						for _, status := range []int{429, 503} {
							failure := types.NewErrorWithStatusCode(errors.New("overload"), types.ErrorCodeBadResponseStatusCode, status)
							assert.False(t, service.ShouldRetryRelayError(c, failure, 3))
						}
					}
					c.Status(http.StatusNoContent)
				})
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"model":"claude-opus-5","tools":[{"type":"web_search_20250305","name":"web_search"}]}`))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				require.Equal(t, tc.status, w.Code, w.Body.String())
			})
		}
	}
}

// Keep each policy failure on the real target ID, so an ID mismatch
// cannot make these tests pass before the actual rule is evaluated.
func TestStrictClaudeTargetRestrictions(t *testing.T) {
	db := setupChannelRoutingTestDB(t, "sqlite")
	const m = "claude-opus-4-8"
	ch := &model.Channel{Id: 177, Group: "dedicated", Type: constant.ChannelTypeAnthropic, Key: "fixture", Status: common.ChannelStatusEnabled, Models: m, BaseURL: lo.ToPtr("https://supplier.invalid")}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	// The cache indexes group names from abilities, not channel rows.
	require.NoError(t, db.Create(&model.Ability{Group: "other", ChannelId: ch.Id, Model: m, Enabled: false}).Error)
	t.Setenv("CLAUDE_STRICT_CHANNEL_ID", "177")
	for _, tc := range []struct {
		name, col     string
		bad, original any
	}{
		{"mixed override", "param_override", `{"operations":[{"mode":"set","path":"stream","value":true},{"mode":"return_error","value":"deny"}]}`, ""},
		{"incompatible policy", "settings", `{"claude_safety_refusal":true}`, ""},
		{"disabled", "status", common.ChannelStatusManuallyDisabled, common.ChannelStatusEnabled},
		{"insecure", "base_url", "http://supplier.invalid", "https://supplier.invalid"},
		{"wrong group", "group", "other", "dedicated"},
		{"wrong type", "type", constant.ChannelTypeOpenAI, constant.ChannelTypeAnthropic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, cached := range []bool{false, true} {
				common.MemoryCacheEnabled = cached
				model.InitChannelCache()
				require.NotNil(t, strictClaudeChannel("dedicated", m, nil))
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 177).Update(tc.col, tc.bad).Error)
				model.InitChannelCache()
				assert.Nil(t, strictClaudeChannel("dedicated", m, nil))
				require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", 177).Update(tc.col, tc.original).Error)
			}
		})
	}
}

// Use one existing channel for both arms. No second channel, token creation
// or mutation of routing state should be needed for the canary.
func TestStrictClaudeTokenCanary(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupChannelRoutingTestDB(t, "sqlite")
	const name = "claude-haiku-5-5"
	const streamOverride = `{"operations":[{"mode":"set","path":"stream","value":true,"conditions":[{"path":"model","mode":"full","value":"claude-haiku-5-5"}]}]}`
	ch := &model.Channel{Id: 177, Group: "dedicated", Type: constant.ChannelTypeAnthropic, Key: "fixture", Models: name, Status: common.ChannelStatusEnabled,
		BaseURL: lo.ToPtr("https://supplier.invalid"), ParamOverride: lo.ToPtr(streamOverride),
		OtherSettings: `{"claude_system_binding":true,"claude_client_version_check":true,"claude_signature_check":true,"claude_cache_session":true,"claude_computer_fallback":true,"claude_computer_toolset_channels":{"claude-haiku-5-5":999}}`}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	t.Setenv("CLAUDE_STRICT_GROUP", "dedicated")
	t.Setenv("CLAUDE_STRICT_PREWARM", "")
	t.Setenv("CLAUDE_STRICT_CHANNEL_ID", fmt.Sprint(ch.Id))
	for _, cached := range []bool{false, true} {
		common.MemoryCacheEnabled = cached
		model.InitChannelCache()
		for _, tc := range []struct {
			name, configured, tokenGroup string
			token                        int
			strict                       bool
		}{
			{"selected", "901", "dedicated", 901, true},
			{"control on same channel", "901", "dedicated", 902, false},
			{"no cohort configured", "", "dedicated", 901, false},
			{"invalid cohort", "901,902", "dedicated", 901, false},
			{"no token ID", "901", "dedicated", 0, false},
			{"implicit user group", "901", "", 901, false},
			{"auto token", "901", "auto", 901, false},
			{"selected again", "901", "dedicated", 901, true},
		} {
			t.Run(fmt.Sprintf("%s/cache=%v", tc.name, cached), func(t *testing.T) {
				t.Setenv("CLAUDE_STRICT_TOKEN_ID", tc.configured)
				router := gin.New()
				router.POST("/v1/messages", func(c *gin.Context) {
					common.SetContextKey(c, constant.ContextKeyUserId, 7)
					common.SetContextKey(c, constant.ContextKeyUsingGroup, "dedicated")
					common.SetContextKey(c, constant.ContextKeyTokenGroup, tc.tokenGroup)
					common.SetContextKey(c, constant.ContextKeyTokenId, tc.token)
				}, Distribute(), func(c *gin.Context) {
					assert.Equal(t, ch.Id, common.GetContextKeyInt(c, constant.ContextKeyChannelId))
					assert.Equal(t, tc.strict, common.GetContextKeyBool(c, constant.ContextKeyStrictClaude))
					assert.Equal(t, tc.strict, service.GetChannelConstraints(c).SuppressesRetry())
					settings, _ := common.GetContextKeyType[dto.ChannelSettings](c, constant.ContextKeyChannelSetting)
					other, _ := common.GetContextKeyType[dto.ChannelOtherSettings](c, constant.ContextKeyChannelOtherSetting)
					assert.True(t, other.ClaudeSystemBinding && other.ClaudeClientVersionCheck && other.ClaudeSignatureCheck)
					assert.False(t, other.ClaudeUpstreamRejections)
					assert.Equal(t, tc.strict, settings.PassThroughBodyEnabled)
					assert.Equal(t, !tc.strict, other.ClaudeComputerFallback)
					assert.Equal(t, !tc.strict, other.ClaudeCacheSession)
					assert.Equal(t, !tc.strict, len(other.ClaudeComputerToolsetChannels) > 0)
					assert.Equal(t, !tc.strict, len(common.GetContextKeyStringMap(c, constant.ContextKeyChannelParamOverride)) > 0)
					c.Status(http.StatusNoContent)
				})
				req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-haiku-5-5","metadata":{"user_id":"canary-fixture"},"tools":[{"type":"computer_toolset_20260801"}]}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Token-Id", "901")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusNoContent, rec.Code)
			})
		}
	}
	t.Run("affinity constraints", func(t *testing.T) {
		t.Setenv("CLAUDE_STRICT_TOKEN_ID", "901")
		cfg := operation_setting.GetChannelAffinitySetting()
		old := *cfg
		t.Cleanup(func() { *cfg = old })
		cfg.Enabled = true
		cfg.Rules = []operation_setting.ChannelAffinityRule{{
			Name: "strict fixture", ModelRegex: []string{"^claude-"}, SessionMode: "strict", IncludeUsingGroup: true,
			KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Fixture-Session"}},
		}}
		session := common.GetUUID()
		fresh := func() *gin.Context {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			c.Request.Header.Set("X-Fixture-Session", session)
			common.SetContextKey(c, constant.ContextKeyUsingGroup, "dedicated")
			common.SetContextKey(c, constant.ContextKeyTokenGroup, "dedicated")
			common.SetContextKey(c, constant.ContextKeyTokenId, 901)
			return c
		}
		cfg.Rules[0].ParamOverrideTemplate = map[string]any{"operations": []any{map[string]any{"mode": "return_error", "value": "blocked"}}}
		c := fresh()
		distributeStrictClaude(c, "dedicated", name)
		require.Equal(t, 503, c.Writer.Status(), "a rejecting template cannot be discarded")
		cfg.Rules[0].ParamOverrideTemplate = nil
		seed := fresh()
		_, bound := service.GetPreferredChannelByAffinity(seed, name, "dedicated")
		require.False(t, bound)
		service.RecordChannelAffinity(seed, 999)
		defer service.ClearCurrentChannelAffinityCache(seed)
		c = fresh()
		distributeStrictClaude(c, "dedicated", name)
		require.Equal(t, 503, c.Writer.Status(), "a conflicting binding must not move silently")
		id, found := service.GetPreferredChannelByAffinity(fresh(), name, "dedicated")
		assert.True(t, found)
		assert.Equal(t, 999, id)
	})
	var saved model.Channel
	require.NoError(t, db.First(&saved, ch.Id).Error)
	require.NotNil(t, saved.ParamOverride)
	assert.Equal(t, streamOverride, *saved.ParamOverride)
	assert.Equal(t, ch.OtherSettings, saved.OtherSettings)
}

func TestStrictClaudePrewarmScope(t *testing.T) {
	t.Setenv("CLAUDE_STRICT_GROUP", "dedicated")
	t.Setenv("CLAUDE_STRICT_TOKEN_ID", "901")
	t.Setenv("CLAUDE_STRICT_CHANNEL_ID", "177")
	t.Setenv("CLAUDE_STRICT_PREWARM", "1")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyUsingGroup, "dedicated")
	common.SetContextKey(c, constant.ContextKeyTokenGroup, "dedicated")
	common.SetContextKey(c, constant.ContextKeyTokenId, 901)
	common.SetContextKey(c, constant.ContextKeyChannelId, 177)
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://supplier.invalid")
	common.SetContextKey(c, constant.ContextKeyChannelKey, "fixture")
	assert.Empty(t, service.StrictClaudeGroup(c))
	scope, route := service.ClaudeHistoryRoute(c)
	require.NotEmpty(t, scope)
	require.NotEmpty(t, route)
	t.Setenv("CLAUDE_STRICT_PREWARM", "")
	assert.Equal(t, "dedicated", service.StrictClaudeGroup(c))
	active, now := service.ClaudeHistoryRoute(c)
	assert.Equal(t, scope, active)
	assert.Equal(t, route, now)
	common.SetContextKey(c, constant.ContextKeyChannelId, 999)
	other, _ := service.ClaudeHistoryRoute(c)
	assert.Empty(t, other)
	common.SetContextKey(c, constant.ContextKeyChannelId, 177)
	common.SetContextKey(c, constant.ContextKeyTokenId, 902)
	control, _ := service.ClaudeHistoryRoute(c)
	assert.Empty(t, control)
	assert.Empty(t, service.StrictClaudeGroup(c))
}

// An account can have several credentials. Target the authenticated user and
// the effective group, without merging sessions or granting model access.
func TestStrictClaudeAccountGroup(t *testing.T) {
	require.NoError(t, i18n.Init())
	db := setupChannelRoutingTestDB(t, "sqlite")
	t.Setenv("CLAUDE_STRICT_GROUP", "dedicated")
	t.Setenv("CLAUDE_STRICT_CHANNEL_ID", "177")
	t.Setenv("CLAUDE_STRICT_PREWARM", "")
	t.Setenv("CLAUDE_STRICT_TOKEN_ID", "901") // a stale selector must not enroll another user
	const m = "claude-opus-4-8"
	ch := &model.Channel{Id: 177, Group: "dedicated,ordinary", Type: constant.ChannelTypeAnthropic, Key: "fixture", Status: common.ChannelStatusEnabled, Models: m, BaseURL: lo.ToPtr("https://supplier.invalid")}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, ch.AddAbilities(db))
	t.Run("selector without a token list", func(t *testing.T) {
		t.Setenv("CLAUDE_STRICT_USER_ID", "42")
		t.Setenv("CLAUDE_STRICT_TOKEN_ID", "")
		contextFor := func(id int) *gin.Context {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			common.SetContextKey(c, constant.ContextKeyUsingGroup, "dedicated")
			common.SetContextKey(c, constant.ContextKeyUserGroup, "dedicated")
			require.NoError(t, SetupContextForToken(c, &model.Token{UserId: 42, Id: id}))
			return c
		}
		one, two := contextFor(501), contextFor(502)
		for _, c := range []*gin.Context{one, two} {
			selected := service.StrictClaudeGroup(c)
			require.Equal(t, "dedicated", selected)
			distributeStrictClaude(c, selected, m)
			require.False(t, c.IsAborted())
		}
		first, route := service.ClaudeHistoryRoute(one)
		second, sameRoute := service.ClaudeHistoryRoute(two)
		require.NotEmpty(t, first)
		require.NotEmpty(t, second)
		assert.NotEqual(t, first, second)
		assert.NotEmpty(t, route)
		assert.Equal(t, route, sameRoute)
		bad := contextFor(503)
		common.SetContextKey(bad, constant.ContextKeyUsingGroup, "ordinary")
		distributeStrictClaude(bad, service.StrictClaudeGroup(bad), m)
		assert.Equal(t, http.StatusForbidden, bad.Writer.Status())
	})
	for _, cached := range []bool{false, true} {
		common.MemoryCacheEnabled = cached
		model.InitChannelCache()
		for _, tc := range []struct {
			name, configured, userGroup, tokenGroup, effective string
			user, token                                        int
			want                                               bool
		}{
			{"first key", "42", "ordinary", "dedicated", "dedicated", 42, 901, true},
			{"second key", "42", "dedicated", "dedicated", "dedicated", 42, 902, true},
			{"new key", "42", "dedicated", "dedicated", "dedicated", 42, 4905, true},
			{"inherited group", "42", "dedicated", "", "dedicated", 42, 903, true},
			{"other user", "42", "dedicated", "dedicated", "dedicated", 55, 901, false},
			{"other group", "42", "dedicated", "ordinary", "ordinary", 42, 901, false},
			{"other group inherited", "42", "ordinary", "", "ordinary", 42, 901, false},
			{"auto is not an explicit group", "42", "dedicated", "auto", "dedicated", 42, 901, false},
			{"missing user", "42", "dedicated", "dedicated", "dedicated", 0, 901, false},
			{"not a token request", "42", "dedicated", "dedicated", "dedicated", 42, 0, false},
			{"invalid account setting", "42,55", "dedicated", "dedicated", "dedicated", 42, 901, false},
			{"explicitly empty account setting", "", "dedicated", "dedicated", "dedicated", 42, 901, false},
		} {
			t.Run(fmt.Sprintf("%s/cache=%t", tc.name, cached), func(t *testing.T) {
				t.Setenv("CLAUDE_STRICT_USER_ID", tc.configured)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				c.Request.Header.Set("X-User-ID", "42")
				common.SetContextKey(c, constant.ContextKeyUserGroup, tc.userGroup)
				common.SetContextKey(c, constant.ContextKeyUsingGroup, tc.effective)
				require.NoError(t, SetupContextForToken(c, &model.Token{UserId: tc.user, Id: tc.token, Group: tc.tokenGroup}))
				selected := service.StrictClaudeGroup(c)
				if tc.want {
					require.Equal(t, "dedicated", selected)
					distributeStrictClaude(c, selected, m)
					require.False(t, c.IsAborted())
					assert.Equal(t, 177, common.GetContextKeyInt(c, constant.ContextKeyChannelId))
					assert.True(t, service.GetChannelConstraints(c).SuppressesRetry())
				} else {
					require.Empty(t, selected)
					common.SetContextKey(c, constant.ContextKeyChannelId, 177)
					common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://supplier.invalid")
					common.SetContextKey(c, constant.ContextKeyChannelKey, "fixture")
				}
				scope, _ := service.ClaudeHistoryRoute(c)
				assert.Equal(t, tc.want, scope != "")
			})
		}
	}
}
