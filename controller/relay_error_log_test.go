package controller

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestProcessChannelErrorUsesSnapshotWithoutLeakingChannelMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousDB, previousLogDB := model.DB, model.LOG_DB
	previousRedisEnabled := common.RedisEnabled
	previousMainDatabaseType := common.MainDatabaseType()
	previousLogDatabaseType := common.LogDatabaseType()
	previousErrorLogEnabled := constant.ErrorLogEnabled

	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, database.AutoMigrate(&model.User{}, &model.Log{}))
	model.DB, model.LOG_DB = database, database
	common.RedisEnabled = false
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	constant.ErrorLogEnabled = true
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.RedisEnabled = previousRedisEnabled
		common.SetDatabaseTypes(previousMainDatabaseType, previousLogDatabaseType)
		constant.ErrorLogEnabled = previousErrorLogEnabled
		require.NoError(t, sqlDB.Close())
	})

	require.NoError(t, database.Create(&model.User{Id: 7, Username: "log-owner", Group: "default"}).Error)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Set("id", 7)
	ctx.Set("username", "log-owner")
	ctx.Set("token_name", "test-token")
	ctx.Set("token_id", 11)
	ctx.Set("original_model", "gpt-test")
	ctx.Set("group", "default")
	ctx.Set("channel_id", 202)
	ctx.Set("channel_name", "mutable-context-channel")
	ctx.Set("channel_type", 9)
	ctx.Set("use_channel", []string{"101"})
	common.SetContextKey(ctx, constant.ContextKeyRequestStartTime, time.Now().Add(-time.Second))

	channelSnapshot := types.ChannelError{
		ChannelId:   101,
		ChannelType: 1,
		ChannelName: "snapshot-channel",
		AutoBan:     false,
	}
	apiErr := types.NewOpenAIError(errors.New("upstream failed"), types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway)

	processChannelError(ctx, channelSnapshot, apiErr, nil)

	var stored model.Log
	require.NoError(t, database.First(&stored).Error)
	assert.Equal(t, channelSnapshot.ChannelId, stored.ChannelId)
	storedOther, err := common.StrToMap(stored.Other)
	require.NoError(t, err)
	assert.Equal(t, float64(http.StatusBadGateway), storedOther["status_code"])
	for _, key := range []string{"channel_id", "channel_name", "channel_type"} {
		assert.NotContains(t, storedOther, key)
	}
	adminInfo, ok := storedOther["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []any{"101"}, adminInfo["use_channel"])

	logs, total, err := model.GetUserLogs(7, model.LogFilter{Type: model.LogTypeError}, 0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, logs, 1)
	assert.Equal(t, channelSnapshot.ChannelId, logs[0].ChannelId)
	assert.Empty(t, logs[0].ChannelName)
	userOther, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	assert.NotContains(t, userOther, "admin_info")
	for _, key := range []string{"channel_id", "channel_name", "channel_type"} {
		assert.NotContains(t, userOther, key)
	}
}

// TestClaudeErrorPassthrough covers claude_error_passthrough on a channel that
// also passes the request body through: the client gets an official error as the
// API wrote it, and no error, header or log of its own tells it about the
// upstream.
func TestClaudeErrorPassthrough(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Token{}, &model.Channel{}, &model.UserSubscription{}, &model.Log{}))
	previousErrorLog, previousCount, previousPassthrough := constant.ErrorLogEnabled, constant.CountToken, common.RelayErrorPassthrough
	constant.ErrorLogEnabled, constant.CountToken, common.RelayErrorPassthrough = true, false, true
	t.Cleanup(func() {
		constant.ErrorLogEnabled, constant.CountToken, common.RelayErrorPassthrough = previousErrorLog, previousCount, previousPassthrough
	})
	previousRatios := ratio_setting.ModelRatio2JSONString()
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{"claude-opus-4-8":2.5}`))
	t.Cleanup(func() { require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(previousRatios)) })
	previousStreamingTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = previousStreamingTimeout })
	service.InitHttpClient()
	const quota = 1 << 40
	require.NoError(t, db.Create(&model.User{Id: 601, AffCode: "601", Username: "fixture601", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default", Quota: quota}).Error)
	token := model.Token{Id: 71, UserId: 601, Key: "passthrough-fixture", Name: "fixture", Group: "default", RemainQuota: quota, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)

	const (
		upstreamID = "20261223103542upstreamref"
		general    = "The model request failed. Contact support with the request ID. (request id: local-request)"
		on         = `{"claude_error_passthrough":true,"claude_required_fields":true}`
		valid      = `{"model":"claude-opus-4-8","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
		streamed   = `{"model":"claude-opus-4-8","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
		started    = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-4-8\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n"
	)
	official := func(errorType, message string) string {
		body, err := common.Marshal(gin.H{"type": "error", "error": gin.H{"type": errorType, "message": message}})
		require.NoError(t, err)
		return string(body)
	}
	for _, tc := range []struct {
		name       string
		settings   string
		request    string
		status     int // 0 closes the connection without an answer
		body       string
		wantStatus int
		wantType   string
		want       string
		wantReason string // what only administrators see
	}{
		{
			name: "rejection without the request IDs of two relays", settings: on, request: valid, status: 400,
			body:       official("invalid_request_error", "messages.1.content.0: Invalid `signature` in `thinking` block (request id: inner) (request id: "+upstreamID+")"),
			wantStatus: 400, wantType: "invalid_request_error", want: "messages.1.content.0: Invalid `signature` in `thinking` block",
			wantReason: upstreamID,
		},
		{
			name: "link to the official documentation", settings: on, request: valid, status: 400,
			body:       official("invalid_request_error", "Unexpected value(s) `x` for the `anthropic-beta` header. Please consult our documentation at platform.claude.com/docs or try again without the header."),
			wantStatus: 400, wantType: "invalid_request_error", want: "Unexpected value(s) `x` for the `anthropic-beta` header. Please consult our documentation at platform.claude.com/docs or try again without the header.",
		},
		{
			name: "address that only looks official", settings: on, request: valid, status: 400,
			body:       official("invalid_request_error", "Could not process image, see https://claude.com.relay-host.cn/help"),
			wantStatus: 400, wantType: "invalid_request_error", want: "Could not process image, see https://***",
		},
		{
			name: "overloaded", settings: on, request: valid, status: 529, body: official("overloaded_error", "Overloaded"),
			wantStatus: 529, wantType: "overloaded_error", want: "Overloaded",
		},
		{
			name: "rate limit without the organization of the upstream", settings: on, request: valid, status: 429,
			body:       official("rate_limit_error", "This request would exceed your organization's rate limit of 50,000 input tokens per minute (org: 0f3c1a52-7349-4fc2-b838-297c50bdc927, model: claude-opus-4-8)."),
			wantStatus: 429, wantType: "rate_limit_error", want: "This request would exceed your organization's rate limit of 50,000 input tokens per minute (org: ***, model: claude-opus-4-8).",
			wantReason: "0f3c1a52-7349-4fc2-b838-297c50bdc927",
		},
		{
			name: "type a relay did not get", settings: on, request: valid, status: 400, body: official("upstream_error", "tools.0.custom.input_schema.type: Field required"),
			wantStatus: 400, wantType: "invalid_request_error", want: "tools.0.custom.input_schema.type: Field required",
		},
		{
			name: "error during a stream", settings: on, request: streamed, status: 200,
			body:       started + "event: error\ndata: " + official("api_error", "Internal server error (request id: "+upstreamID+")") + "\n\n",
			wantStatus: 200, wantType: "api_error", want: "Internal server error",
			wantReason: upstreamID,
		},
		{
			name: "gateway rejects what the official API requires", settings: on, request: `{"model":"claude-opus-4-8","messages":[{"role":"user","content":"hi"}]}`,
			wantStatus: 400, wantType: "invalid_request_error", want: "max_tokens: Field required",
		},
		{
			name: "upstream balance under an official type", settings: on, request: valid, status: 400,
			body:       official("invalid_request_error", "credit insufficient balance: balance=0 required=84"),
			wantStatus: 500, wantType: "api_error", want: general, wantReason: "status_code=400, invalid_request_error: credit insufficient balance: balance=0 required=84",
		},
		{
			name: "key of the upstream", settings: on, request: valid, status: 401, body: official("authentication_error", "invalid x-api-key"),
			wantStatus: 500, wantType: "api_error", want: general, wantReason: "status_code=401, authentication_error: invalid x-api-key",
		},
		{
			name: "cloud behind the upstream", settings: on, request: valid, status: 400,
			body:       official("invalid_request_error", "InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, ValidationException: bad input"),
			wantStatus: 500, wantType: "api_error", want: general, wantReason: "Bedrock Runtime",
		},
		{
			name: "busy account pool", settings: on, request: valid, status: 400,
			body:       official("api_error", "No available accounts: no available accounts"),
			wantStatus: 503, wantType: "overloaded_error", want: general, wantReason: "No available accounts",
		},
		{
			name: "error type of a relay", settings: on, request: valid, status: 401, body: official("new_api_error", "Invalid token"),
			wantStatus: 500, wantType: "api_error", want: general, wantReason: "status_code=401, new_api_error: Invalid token",
		},
		{
			name: "unreadable answer", settings: on, request: valid, status: 502, body: "<html>relay.example.net | 502</html>",
			wantStatus: 502, wantType: "api_error", want: general, wantReason: "bad response status code 502",
		},
		{
			name: "no connection", settings: on, request: valid,
			wantStatus: 500, wantType: "api_error", want: general, wantReason: "do request failed",
		},
		{
			name: "setting off", settings: `{}`, request: valid, status: 400,
			body:       official("invalid_request_error", "Please consult our documentation at platform.claude.com/docs (request id: "+upstreamID+")"),
			wantStatus: 400, wantType: "invalid_request_error", want: "Please consult our documentation at ***/docs (request id: " + upstreamID + ") (request id: local-request)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, db.Where("1 = 1").Delete(&model.Log{}).Error)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(tc.body, "event:") {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.Header().Set(common.RequestIdKey, upstreamID)
				w.Header().Set("Request-Id", "req_upstream")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			setting := `{"pass_through_body_enabled":true}`
			channel := &model.Channel{Id: 81, Name: "fixture", Type: constant.ChannelTypeAnthropic, Key: "fixture", Status: common.ChannelStatusEnabled, BaseURL: &upstream.URL, Models: "claude-opus-4-8", Group: "default", Setting: &setting, OtherSettings: tc.settings}

			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				c.Set("id", 601)
				c.Set(common.RequestIdKey, "local-request")
			})
			engine.POST("/v1/messages", middleware.RouteTag("relay"), func(c *gin.Context) {
				common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
				common.SetContextKey(c, constant.ContextKeyUserGroup, "default")
				require.NoError(t, middleware.SetupContextForToken(c, &token))
				require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, "claude-opus-4-8"))
				Relay(c, types.RelayFormatClaude)
			})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(tc.request))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("anthropic-version", "2023-06-01")
			engine.ServeHTTP(recorder, request)

			assert.Equal(t, tc.wantStatus, recorder.Code)
			got := strings.TrimSpace(recorder.Body.String())
			if strings.HasPrefix(tc.body, "event:") {
				_, event, found := strings.Cut(got, "event: error\n")
				require.True(t, found, got)
				got = strings.TrimPrefix(event, "data: ")
			}
			assert.JSONEq(t, official(tc.wantType, tc.want), got)
			assert.Equal(t, "local-request", recorder.Header().Get(common.RequestIdKey))
			assert.Empty(t, recorder.Header().Get("Request-Id"))

			logs, _, err := model.GetUserLogs(601, model.LogFilter{Type: model.LogTypeError}, 0, 10)
			require.NoError(t, err)
			if tc.wantReason == "" {
				return
			}
			require.Len(t, logs, 1)
			assert.NotContains(t, logs[0].Content+logs[0].Other, tc.wantReason, "the owner of the log")
			var stored model.Log
			require.NoError(t, db.First(&stored).Error)
			storedOther, err := common.StrToMap(stored.Other)
			require.NoError(t, err)
			adminInfo, ok := storedOther["admin_info"].(map[string]any)
			require.True(t, ok)
			assert.Contains(t, adminInfo["reject_reason"], tc.wantReason, "administrators")
		})
	}
}
