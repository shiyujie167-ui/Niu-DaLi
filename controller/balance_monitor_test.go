package controller

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestBalanceMonitorCheckAlert(t *testing.T) {
	previousDB := model.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.BalanceMonitorSite{}))
	model.DB = db

	var messages []map[string]any
	feishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		body, _ := io.ReadAll(r.Body)
		if common.Unmarshal(body, &payload) == nil {
			messages = append(messages, payload)
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"success"}`)
	}))
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = map[string]string{
		balanceMonitorFeishuWebhookOption: feishu.URL,
		balanceMonitorFeishuSecretOption:  "sign-secret",
	}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		feishu.Close()
		model.DB = previousDB
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
	})

	site := &model.BalanceMonitorSite{Name: "Upstream A", BaseUrl: "https://a.example.com", Kind: "newapi", Unit: "cny", AlertThreshold: 100, AlertRepeatMinutes: 60, Enabled: true}
	require.NoError(t, site.Insert())
	const start = int64(1_800_000_000)
	const hour = int64(3600)
	steps := []struct {
		name          string
		repeatMinutes int
		balance       float64
		at            int64
		wantText      string
		wantAlertedAt int64
	}{
		{"dropping below the threshold alerts at once", 60, 80, start, "【余额报警】上游「Upstream A」余额 ¥80.00，低于报警阈值 ¥100.00", start},
		{"staying below within the reminder interval sends nothing", 60, 60, start + 300, "", start},
		{"staying below for the reminder interval reminds again", 60, 50, start + hour, "【余额报警】上游「Upstream A」余额 ¥50.00", start + hour},
		{"recovering above the threshold sends a recovery notice", 60, 500, start + hour + 300, "【余额恢复】上游「Upstream A」余额 ¥500.00", 0},
		{"staying above the threshold sends nothing", 60, 600, start + hour + 600, "", 0},
		{"with no reminder interval, dropping below still alerts once", 0, 70, start + 2*hour, "【余额报警】上游「Upstream A」余额 ¥70.00", start + 2*hour},
		{"with no reminder interval, staying below a day later sends nothing", 0, 40, start + 26*hour, "", start + 2*hour},
	}
	for _, step := range steps {
		before := len(messages)
		site.AlertRepeatMinutes = step.repeatMinutes
		balanceMonitorCheckAlert(t.Context(), site, step.balance, step.at)

		stored, err := model.GetBalanceMonitorSiteById(site.Id)
		require.NoError(t, err)
		assert.Equal(t, step.wantAlertedAt, stored.AlertedAt, step.name)
		if step.wantText == "" {
			assert.Len(t, messages, before, step.name)
			continue
		}
		require.Len(t, messages, before+1, step.name)
		message := messages[before]
		assert.Contains(t, message["content"].(map[string]any)["text"], step.wantText, step.name)
		assert.NotEmpty(t, message["sign"], "a signing secret adds the Feishu signature")
	}
}

// TestBalanceMonitorLoginNewAPI 覆盖 New API 几代登录和生成访问令牌的接口：
// rc.22 前用会话 Cookie；rc.22 起登录返回登录令牌；rc.34 起生成令牌要再验证密码；
// rc.41 起改为按权限创建令牌，旧接口取消。
func TestBalanceMonitorLoginNewAPI(t *testing.T) {
	const (
		legacyLogin  = `{"success":true,"message":"","data":{"id":42,"username":"ops"}}`
		sessionLogin = `{"success":true,"message":"","data":{"access_token":"session-token","token_type":"Bearer","user":{"id":42,"username":"ops"}}}`
		proofNeeded  = `{"success":false,"code":"SECURITY_PROOF_REQUIRED","message":"Additional verification required"}`
		verified     = `{"success":true,"message":"","data":{"proof_token":"proof-1","method":"password","scope":"access_token.generate"}}`
	)
	tests := []struct {
		name string
		// login 是登录接口的响应；scoped 表示上游有按权限创建令牌的接口，
		// verify 不为空表示生成令牌前要验证身份，值是验证接口的响应。
		login      string
		scoped     bool
		verify     string
		wantCalls  []string
		wantVerify string
		wantErr    string
	}{
		{
			name:      "a cookie session generates the access token",
			login:     legacyLogin,
			wantCalls: []string{"POST /api/user/login", "GET /api/user/token cookie"},
		},
		{
			name:      "a session token generates the access token on an upstream without scoped tokens",
			login:     sessionLogin,
			wantCalls: []string{"POST /api/user/login", "POST /api/user/access_tokens bearer", "GET /api/user/token bearer"},
		},
		{
			name:       "the password is verified again when the upstream asks for it",
			login:      sessionLogin,
			verify:     verified,
			wantCalls:  []string{"POST /api/user/login", "POST /api/user/access_tokens bearer", "GET /api/user/token bearer", "POST /api/verify bearer", "GET /api/user/token bearer proof-1"},
			wantVerify: `{"method":"password","scope":"access_token.generate","password":"secret-pass"}`,
		},
		{
			name:       "a scoped token that can only read the profile is created when supported",
			login:      sessionLogin,
			scoped:     true,
			verify:     verified,
			wantCalls:  []string{"POST /api/user/login", "POST /api/user/access_tokens bearer", "POST /api/verify bearer", "POST /api/user/access_tokens bearer proof-1"},
			wantVerify: `{"method":"password","scope":"access_token.generate","password":"secret-pass","context":{"scopes":["profile:read"],"expires_at":0}}`,
		},
		{
			name:       "a rejected verification reports the upstream's message",
			login:      sessionLogin,
			scoped:     true,
			verify:     `{"success":false,"code":"VERIFICATION_FAILED","message":"Verification failed"}`,
			wantCalls:  []string{"POST /api/user/login", "POST /api/user/access_tokens bearer", "POST /api/verify bearer"},
			wantVerify: `{"method":"password","scope":"access_token.generate","password":"secret-pass","context":{"scopes":["profile:read"],"expires_at":0}}`,
			wantErr:    "Verification failed",
		},
		{
			name:      "a wrong password reports the upstream's message",
			login:     `{"success":false,"message":"用户名或密码错误，或用户已被封禁"}`,
			wantCalls: []string{"POST /api/user/login"},
			wantErr:   "上游登录失败：用户名或密码错误，或用户已被封禁",
		},
		{
			name:      "an account with two-factor authentication is refused",
			login:     `{"success":true,"message":"请输入两步验证码","data":{"require_2fa":true}}`,
			wantCalls: []string{"POST /api/user/login"},
			wantErr:   "两步验证",
		},
		{
			name:      "an account whose sign-in needs another verification is refused",
			login:     `{"success":true,"message":"","data":{"require_verification":true,"flow_token":"flow-1","methods":[{"method":"passkey","available":true}]}}`,
			wantCalls: []string{"POST /api/user/login"},
			wantErr:   "两步验证",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			var loginBody, verifyBody, createBody string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				call := r.Method + " " + r.URL.Path
				if r.Header.Get("Cookie") == "session=s1" {
					call += " cookie"
				}
				if r.Header.Get("Authorization") == "Bearer session-token" {
					call += " bearer"
				}
				proof := r.Header.Get("X-Security-Proof")
				calls = append(calls, strings.TrimSpace(call+" "+proof))
				if r.URL.Path != "/api/user/login" {
					assert.Equal(t, "42", r.Header.Get("New-Api-User"))
				}
				needsProof := tt.verify != "" && proof != "proof-1"
				switch {
				case r.URL.Path == "/api/user/login":
					loginBody = string(body)
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "s1", HttpOnly: true})
					_, _ = io.WriteString(w, tt.login)
				case r.URL.Path == "/api/verify":
					verifyBody = string(body)
					_, _ = io.WriteString(w, tt.verify)
				case r.URL.Path == "/api/user/access_tokens" && tt.scoped:
					createBody = string(body)
					if needsProof {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, proofNeeded)
						return
					}
					_, _ = io.WriteString(w, `{"success":true,"message":"","data":{"token":"generated-token","item":{"id":5}}}`)
				case r.URL.Path == "/api/user/token" && !tt.scoped:
					if needsProof {
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, proofNeeded)
						return
					}
					_, _ = io.WriteString(w, `{"success":true,"message":"","data":"generated-token"}`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":{"message":"Invalid URL","type":"invalid_request_error"}}`)
				}
			}))
			t.Cleanup(server.Close)

			token, userId, err := balanceMonitorLoginNewAPI(t.Context(), server.URL, "ops", "secret-pass")

			assert.Equal(t, tt.wantCalls, calls)
			assert.JSONEq(t, `{"username":"ops","password":"secret-pass"}`, loginBody)
			if tt.wantVerify != "" {
				assert.JSONEq(t, tt.wantVerify, verifyBody)
			}
			if tt.scoped {
				assert.JSONEq(t, `{"name":"余额监控","scopes":["profile:read"],"expires_at":0}`, createBody)
			}
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotContains(t, err.Error(), "secret-pass")
				assert.Empty(t, token)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "generated-token", token)
			assert.Equal(t, 42, userId)
		})
	}
}

// sub2apiTestToken 生成一个 Sub2API 登录令牌（JWT）的样子，只有 exp 声明有意义。
func sub2apiTestToken(exp int64) string {
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"user_id":7,"exp":%d}`, exp)))
	return "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9." + claims + ".signature"
}

func TestBalanceMonitorFetchSub2API(t *testing.T) {
	previousDB := model.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	model.DB = db
	t.Cleanup(func() { model.DB = previousDB })

	expired := sub2apiTestToken(time.Now().Add(-time.Hour).Unix())
	valid := sub2apiTestToken(time.Now().Add(time.Hour).Unix())
	revoked := sub2apiTestToken(time.Now().Add(2 * time.Hour).Unix())
	var calls, allCalls []string
	// 模拟 Sub2API：登录令牌走 /api/v1/auth/me，API Key 走 /v1/usage，响应取自真实上游。
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		calls = append(calls, r.URL.Path+" "+credential)
		allCalls = append(allCalls, r.URL.Path+" "+credential)
		switch {
		case r.URL.Path == "/api/v1/auth/me" && credential == valid:
			_, _ = io.WriteString(w, `{"code":0,"message":"success","data":{"id":7,"balance":30}}`)
		case r.URL.Path == "/api/v1/auth/me":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"TOKEN_REVOKED","message":"Token has been revoked"}`)
		case r.URL.Path == "/v1/usage" && (credential == "cr_wallet" || credential == "sk-wallet"):
			_, _ = io.WriteString(w, `{"mode":"unrestricted","isValid":true,"planName":"钱包余额","remaining":12.5,"balance":12.5,"unit":"USD"}`)
		case r.URL.Path == "/v1/usage" && credential == "sk-limited":
			_, _ = io.WriteString(w, `{"mode":"quota_limited","isValid":true,"status":"quota_exhausted","quota":{"limit":50,"used":50,"remaining":0,"unit":"USD"},"remaining":0,"unit":"USD"}`)
		case r.URL.Path == "/v1/usage" && credential == "sk-ip-denied":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"permission_error","message":"Access denied."}}`)
		case r.URL.Path == "/v1/usage" && credential == "sk-upstream-down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"INVALID_API_KEY","message":"Invalid API key"}`)
		}
	}))
	t.Cleanup(server.Close)

	baseURL := server.URL
	otherURL := "https://other-upstream.example.com"
	channels := []*model.Channel{
		{Id: 10, Name: "limited", Key: "sk-limited", Status: common.ChannelStatusEnabled, BaseURL: &baseURL},
		{Id: 11, Name: "ip-denied", Key: "sk-ip-denied", Status: common.ChannelStatusEnabled, BaseURL: &baseURL},
		{Id: 12, Name: "wallet", Key: "sk-wallet\nsk-second", Status: common.ChannelStatusEnabled, BaseURL: &baseURL},
		{Id: 13, Name: "disabled", Key: "sk-disabled", Status: common.ChannelStatusManuallyDisabled, BaseURL: &baseURL},
		{Id: 14, Name: "another upstream", Key: "sk-other-upstream", Status: common.ChannelStatusEnabled, BaseURL: &otherURL},
		{Id: 9, Name: "down", Key: "sk-upstream-down", Status: common.ChannelStatusEnabled, BaseURL: &baseURL},
	}
	for _, channel := range channels {
		require.NoError(t, db.Create(channel).Error)
	}
	newSite := func(id int, credential string, channelIds []int) *model.BalanceMonitorSite {
		site := &model.BalanceMonitorSite{Id: id, BaseUrl: server.URL, Kind: model.BalanceMonitorKindSub2API, Unit: "cny", AccessToken: credential}
		require.NoError(t, site.SetChannelIds(channelIds))
		return site
	}

	tests := []struct {
		name        string
		site        *model.BalanceMonitorSite
		wantBalance float64
		wantErr     []string
		wantCalls   []string
	}{
		{
			name:        "an API key with a custom prefix reads the wallet balance from /v1/usage",
			site:        newSite(1, "cr_wallet", nil),
			wantBalance: 12.5,
			wantCalls:   []string{"/v1/usage cr_wallet"},
		},
		{
			name:        "a valid sign-in token reads the balance from /api/v1/auth/me",
			site:        newSite(2, valid, nil),
			wantBalance: 30,
			wantCalls:   []string{"/api/v1/auth/me " + valid},
		},
		{
			name:      "an expired sign-in token with no bound channel says so and is never sent upstream",
			site:      newSite(3, expired, nil),
			wantErr:   []string{"登录令牌已过期", "没有可用的绑定渠道 Key", "不限额度、不限 IP 的 API Key"},
			wantCalls: nil,
		},
		{
			name:      "a sign-in token the upstream rejects before its expiry is reported with the upstream reason",
			site:      newSite(10, revoked, nil),
			wantErr:   []string{"登录令牌被上游拒绝（HTTP 401：TOKEN_REVOKED Token has been revoked）"},
			wantCalls: []string{"/api/v1/auth/me " + revoked},
		},
		{
			name:        "an expired sign-in token falls back to the first bound channel key that returns a wallet balance",
			site:        newSite(4, expired, []int{14, 13, 12, 11, 10}),
			wantBalance: 12.5,
			wantCalls:   []string{"/v1/usage sk-limited", "/v1/usage sk-ip-denied", "/v1/usage sk-wallet"},
		},
		{
			name:        "the channel that worked last time is tried first",
			site:        newSite(4, expired, []int{14, 13, 12, 11, 10}),
			wantBalance: 12.5,
			wantCalls:   []string{"/v1/usage sk-wallet"},
		},
		{
			name:        "a quota-limited key is not read as the account balance and the bound channels are used instead",
			site:        newSite(5, "sk-limited", []int{12}),
			wantBalance: 12.5,
			wantCalls:   []string{"/v1/usage sk-limited", "/v1/usage sk-wallet"},
		},
		{
			name:      "keys the upstream rejects are reported with its own reason, and the site's own key is not sent twice",
			site:      newSite(6, "sk-ip-denied", []int{11, 10}),
			wantErr:   []string{"上游拒绝了这个 API Key（HTTP 403：Access denied.）", "渠道 #10：这个 API Key 设了额度或速率上限"},
			wantCalls: []string{"/v1/usage sk-ip-denied", "/v1/usage sk-limited"},
		},
		{
			name:      "an upstream error is not retried with the channel keys",
			site:      newSite(7, "sk-upstream-down", []int{12}),
			wantErr:   []string{"/v1/usage 返回 HTTP 502"},
			wantCalls: []string{"/v1/usage sk-upstream-down"},
		},
		{
			name:        "a site with no credential uses its bound channel keys",
			site:        newSite(8, "", []int{12}),
			wantBalance: 12.5,
			wantCalls:   []string{"/v1/usage sk-wallet"},
		},
		{
			name:      "an upstream error on a channel key stops trying the other channels",
			site:      newSite(9, "", []int{9, 12}),
			wantErr:   []string{"没有填写凭据", "渠道 #9：/v1/usage 返回 HTTP 502"},
			wantCalls: []string{"/v1/usage sk-upstream-down"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls = nil
			result, err := balanceMonitorFetchSub2API(t.Context(), tt.site)
			assert.Equal(t, tt.wantCalls, calls)
			if len(tt.wantErr) > 0 {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantBalance, result.Balance)
		})
	}
	assert.NotContains(t, strings.Join(allCalls, " "), "sk-other-upstream", "a key of another upstream is never sent")
	assert.NotContains(t, strings.Join(allCalls, " "), expired, "an expired sign-in token is never sent")
}

func TestBalanceMonitorFetchNewAPIByChannelKey(t *testing.T) {
	previousDB := model.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	model.DB = db
	t.Cleanup(func() { model.DB = previousDB })

	// 模拟 New API：Key 自己剩 7 美元，账户剩 90 美元、已用 8 美元，响应结构取自真实上游。
	var calls []string
	newUpstream := func(name string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			credential := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			calls = append(calls, strings.TrimSpace(name+" "+r.URL.Path+" "+credential))
			switch {
			case r.URL.Path == "/api/status":
				_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":500000}}`)
			case r.URL.Path == "/api/user/self":
				w.WriteHeader(http.StatusUnauthorized)
			case r.URL.Path == "/api/usage/token/" && credential == "sk-account":
				_, _ = io.WriteString(w, `{"code":true,"message":"ok","data":{"object":"token_usage","total_available":3500000,"total_granted":5000000,"total_used":1500000,"unlimited_quota":false,"user_quota":{"total_available":45000000,"total_used":4000000}}}`)
			case r.URL.Path == "/api/usage/token/" && credential == "sk-empty":
				_, _ = io.WriteString(w, `{"code":true,"message":"ok","data":{"total_available":3500000,"unlimited_quota":false,"user_quota":{"total_available":0,"total_used":4000000}}}`)
			case r.URL.Path == "/api/usage/token/" && credential == "sk-key-only":
				_, _ = io.WriteString(w, `{"code":true,"message":"ok","data":{"total_available":3500000,"unlimited_quota":false}}`)
			case r.URL.Path == "/api/usage/token/" && credential == "sk-unknown":
				_, _ = io.WriteString(w, `{"success":false,"message":"failed to get token info"}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}
	// 两个上游在同一个 IP 的不同端口上，是两个不同的服务。
	upstream, neighbour := newUpstream("upstream"), newUpstream("neighbour")
	for id, channel := range map[int]*model.Channel{
		20: {Key: "sk-account", BaseURL: &upstream.URL},
		21: {Key: "sk-key-only", BaseURL: &upstream.URL},
		22: {Key: "sk-neighbour", BaseURL: &neighbour.URL},
		23: {Key: "sk-old-version", BaseURL: &upstream.URL},
		24: {Key: "sk-empty", BaseURL: &upstream.URL},
		25: {Key: "sk-unknown", BaseURL: &upstream.URL},
	} {
		channel.Id, channel.Name, channel.Status = id, fmt.Sprint(id), common.ChannelStatusEnabled
		require.NoError(t, db.Create(channel).Error)
	}

	tests := []struct {
		name        string
		credential  string
		channelIds  []int
		wantBalance float64
		wantUsed    float64
		wantErr     []string
		wantCalls   []string
	}{
		{
			name:        "the account balance is read, not what the key itself has left",
			channelIds:  []int{20},
			wantBalance: 270,
			wantUsed:    24,
			wantCalls:   []string{"upstream /api/usage/token/ sk-account", "upstream /api/status"},
		},
		{
			name:        "a key that may not query the account is skipped",
			channelIds:  []int{21, 24},
			wantBalance: 0,
			wantUsed:    24,
			wantCalls:   []string{"upstream /api/usage/token/ sk-key-only", "upstream /api/usage/token/ sk-empty", "upstream /api/status"},
		},
		{
			name:       "without the account balance the error says how to finish the setup",
			channelIds: []int{21, 25},
			wantErr:    []string{"渠道 #21：上游没有为这个 API Key 开启“允许查询用户额度”", "渠道 #25：/api/usage/token/ 没有返回数据：failed to get token info", "一键获取访问令牌"},
			wantCalls:  []string{"upstream /api/usage/token/ sk-key-only", "upstream /api/usage/token/ sk-unknown"},
		},
		{
			name:       "an upstream without the endpoint is asked once",
			channelIds: []int{23, 25},
			wantErr:    []string{"/api/usage/token/ 返回 HTTP 404", "一键获取访问令牌"},
			wantCalls:  []string{"upstream /api/usage/token/ sk-old-version"},
		},
		{
			name:       "a key for another port of the same host is never sent",
			channelIds: []int{22},
			wantErr:    []string{"没有可用的绑定渠道 Key"},
		},
		{
			name:       "a rejected access token is reported and the channel keys are not used",
			credential: "revoked",
			channelIds: []int{20},
			wantErr:    []string{errBalanceMonitorNeedLogin.Error()},
			wantCalls:  []string{"upstream /api/user/self revoked"},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls = nil
			site := &model.BalanceMonitorSite{Id: 200 + i, BaseUrl: upstream.URL, Kind: model.BalanceMonitorKindNewAPI, Unit: "cny", CnyPerUsd: 3, AccessToken: tt.credential}
			require.NoError(t, site.SetChannelIds(tt.channelIds))
			result, err := balanceMonitorFetch(t.Context(), site)
			assert.Equal(t, tt.wantCalls, calls)
			if len(tt.wantErr) > 0 {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.Contains(t, err.Error(), want)
				}
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tt.wantBalance, result.Balance, 0.001)
			require.NotNil(t, result.Used)
			assert.InDelta(t, tt.wantUsed, *result.Used, 0.001)
		})
	}
}

func TestBalanceMonitorBuildWindowReason(t *testing.T) {
	previousDB, previousLogDB := model.DB, model.LOG_DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.BalanceMonitorSnapshot{}, &model.Log{}, &model.USDAccount{}))
	model.DB, model.LOG_DB = db, db
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })

	const now = int64(1_800_000_000)
	// 站点 1：采样一直成功到 3 小时前，之后每 5 分钟一次的采样都失败。
	for ts := now - 6*3600; ts <= now; ts += 300 {
		snapshot := &model.BalanceMonitorSnapshot{SiteId: 1, Ts: ts, Ok: ts <= now-3*3600, Balance: 100}
		require.NoError(t, model.InsertBalanceMonitorSnapshot(snapshot))
	}
	latest := &model.BalanceMonitorSnapshot{SiteId: 1, Ts: now, Ok: false, Error: "上游拒绝了这个 API Key"}
	site := &model.BalanceMonitorSite{Id: 1}

	tests := []struct {
		name       string
		start, end int64
		now        int64
		want       string
	}{
		{"failing samples are reported as failing, not as a stopped sampling task", now - 24*3600, now, now, "latest_sample_failed"},
		{"no sample for a long time is reported as a stopped sampling task", now - 23*3600, now + 3600, now + 3600, "stale_sample"},
		{"a past time range with good samples is not blamed on later failures", now - 6*3600, now - 3*3600, now, ""},
		{"a past time range without samples says so", now - 48*3600, now - 24*3600, now, "not_enough_samples"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			view := balanceMonitorBuildWindow(site, []int{1}, tt.start, tt.end, tt.now, latest, false)
			assert.Equal(t, tt.want == "", view.Available)
			assert.Equal(t, tt.want, view.Reason)
			assert.Equal(t, float64(tt.end-tt.start)/3600, view.Hours)
		})
	}
}

// TestBalanceMonitorBuildWindowTopUp 验证充值那一段里被抵掉的消耗会补进成本和充值额。
func TestBalanceMonitorBuildWindowTopUp(t *testing.T) {
	const start = int64(1_800_000_000)
	quotaPerCny := common.QuotaPerUnit / balanceMonitorCNYRate()
	type interval struct{ revenue, used, recharge float64 }
	tests := []struct {
		name                             string
		intervals                        []interval
		wantRevenue, wantCost, wantTopUp float64
	}{
		{
			"usage hidden by a top-up is priced like the rest of the range",
			[]interval{{100, 80, 0}, {300, 240, 5000}, {500, 400, 0}},
			900, 720, 5000,
		},
		{
			"several top-ups each get their own usage back",
			[]interval{{600, 480, 0}, {100, 80, 1000}, {50, 40, 1000}},
			750, 600, 2000,
		},
		{
			"a top-up without traffic adds no cost",
			[]interval{{100, 80, 0}, {0, 0, 5000}, {100, 80, 0}},
			200, 160, 5000,
		},
		{
			"little revenue outside the top-up cannot inflate the cost beyond the measured one",
			[]interval{{1, 10, 0}, {300, 240, 5000}, {0, 0, 0}},
			301, 20, 4770,
		},
		{
			"without revenue outside the top-up there is no ratio to apply",
			[]interval{{0, 10, 0}, {300, 240, 5000}, {0, 0, 0}},
			300, 10, 4760,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previousDB, previousLogDB := model.DB, model.LOG_DB
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			require.NoError(t, err)
			require.NoError(t, db.AutoMigrate(&model.BalanceMonitorSnapshot{}, &model.Log{}, &model.USDAccount{}))
			model.DB, model.LOG_DB = db, db
			t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })

			ts, balance := start, 10000.0
			require.NoError(t, model.InsertBalanceMonitorSnapshot(&model.BalanceMonitorSnapshot{SiteId: 1, Ts: ts, Ok: true, Balance: balance}))
			for _, step := range tt.intervals {
				require.NoError(t, db.Create(&model.Log{ChannelId: 1, Type: model.LogTypeConsume, Quota: int(math.Round(step.revenue * quotaPerCny)), CreatedAt: ts + 60}).Error)
				ts += 900
				balance += step.recharge - step.used
				require.NoError(t, model.InsertBalanceMonitorSnapshot(&model.BalanceMonitorSnapshot{SiteId: 1, Ts: ts, Ok: true, Balance: balance}))
			}

			view := balanceMonitorBuildWindow(&model.BalanceMonitorSite{Id: 1}, []int{1}, start, ts, ts, nil, false)
			require.True(t, view.Available, view.Reason)
			assert.InDelta(t, tt.wantRevenue, view.RevenueCny, 0.01)
			assert.InDelta(t, tt.wantCost, view.CostCny, 0.01)
			assert.InDelta(t, tt.wantTopUp, view.TopUpCny, 0.01)
			assert.InDelta(t, tt.wantRevenue-tt.wantCost, view.ProfitCny, 0.01)
			assert.InDelta(t, (tt.wantRevenue-tt.wantCost)/tt.wantRevenue, view.Margin, 0.0001, "the page shows the margin with one decimal")
			assert.InDelta(t, 10000-balance, view.CostCny-view.TopUpCny, 0.01, "cost and top-up still explain the balance change")
		})
	}
}

// TestBalanceMonitorBuildWindowUSDCustomers 验证美元客户的消费按 1 美元 6.65 元计入收入，
// 充值那一段的补算和各渠道收入也包含它。
func TestBalanceMonitorBuildWindowUSDCustomers(t *testing.T) {
	previousDB, previousLogDB := model.DB, model.LOG_DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.BalanceMonitorSnapshot{}, &model.Log{}, &model.USDAccount{}, &model.Channel{}))
	model.DB, model.LOG_DB = db, db
	t.Cleanup(func() { model.DB, model.LOG_DB = previousDB, previousLogDB })

	const start = int64(1_800_000_000)
	const usdUser = 3
	require.NoError(t, db.Create(&model.USDAccount{UserID: usdUser, Rates: map[string]int{}}).Error)
	quotaPerCny := common.QuotaPerUnit / balanceMonitorCNYRate()
	siteLog := func(channelId int, cny float64, ts int64) model.Log {
		return model.Log{ChannelId: channelId, Type: model.LogTypeConsume, Quota: int(math.Round(cny * quotaPerCny)), CreatedAt: ts}
	}
	usdLog := func(channelId, dollars int, ts int64) model.Log {
		return model.Log{UserId: usdUser, ChannelId: channelId, Type: model.LogTypeConsume, CreatedAt: ts,
			Other: fmt.Sprintf(`{"billing_currency":"USD","usd_calculated_units":%d,"usd_rate_bps":5000}`, dollars*500_000)}
	}
	require.NoError(t, db.Create(&[]model.Log{
		siteLog(1, 33.5, start+60), usdLog(1, 10, start+60), // 收入 100，成本 80
		usdLog(1, 30, start+960), siteLog(2, 100.5, start+960), // 收入 300，成本 240，被充值抵掉
		usdLog(2, 100, start+1860), // 收入 665，成本 532
	}).Error)
	for i, balance := range []float64{10000, 9920, 14680, 14148} {
		require.NoError(t, model.InsertBalanceMonitorSnapshot(&model.BalanceMonitorSnapshot{SiteId: 1, Ts: start + int64(i)*900, Ok: true, Balance: balance}))
	}

	end := start + 2700
	view := balanceMonitorBuildWindow(&model.BalanceMonitorSite{Id: 1}, []int{1, 2}, start, end, end, nil, true)
	require.True(t, view.Available, view.Reason)
	assert.InDelta(t, 1065, view.RevenueCny, 0.01)
	assert.InDelta(t, 140, view.RevenueUsd, 0.01)
	assert.InDelta(t, 852, view.CostCny, 0.01)
	assert.InDelta(t, 5000, view.TopUpCny, 0.01)
	assert.InDelta(t, 0.2, view.Margin, 0.0001)
	assert.Equal(t, int64(5), view.Requests)
	require.Len(t, view.Channels, 2)
	assert.Equal(t, 2, view.Channels[0].ChannelId)
	assert.InDelta(t, 765.5, view.Channels[0].Revenue, 0.01)
	assert.InDelta(t, 100, view.Channels[0].RevenueUsd, 0.01)
	assert.InDelta(t, 299.5, view.Channels[1].Revenue, 0.01)
	assert.InDelta(t, 40, view.Channels[1].RevenueUsd, 0.01)
}

func TestBalanceMonitorParseRange(t *testing.T) {
	const now = int64(1_800_000_000)
	const day = int64(24 * 3600)
	tests := []struct {
		name       string
		query      string
		start, end int64
	}{
		{"no time range means the last 24 hours", "", now - day, now},
		{"a start alone runs to now", "start_timestamp=1799990000", 1_799_990_000, now},
		{"an end after now stops at now", "start_timestamp=1799990000&end_timestamp=1800090000", 1_799_990_000, now},
		{"a past time range is kept", "start_timestamp=1799800000&end_timestamp=1799900000", 1_799_800_000, 1_799_900_000},
		{"a start after the end falls back to 24 hours before the end", "start_timestamp=1799950000&end_timestamp=1799900000", 1_799_900_000 - day, 1_799_900_000},
		{"a time range longer than the 30 days of kept samples is cut to 30 days", "start_timestamp=1700000000", now - 30*day, now},
		{"values that are not numbers are ignored", "start_timestamp=abc&end_timestamp=-5", now - day, now},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/api/balance-monitor/?"+tt.query, nil)
			start, end := balanceMonitorParseRange(c, now)
			assert.Equal(t, tt.start, start)
			assert.Equal(t, tt.end, end)
		})
	}
}

func TestBalanceMonitorDiscover(t *testing.T) {
	previousDB := model.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.BalanceMonitorSite{}, &model.BalanceMonitorSnapshot{}))
	model.DB = db

	// 三个模拟上游：Sub2API、New API、两种公开接口都没有的上游。记下每次请求，确认识别只访问公开接口、不带 Key。
	var requests []string
	newUpstream := func(name string, routes map[string]string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, name+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			body, ok := routes[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, body)
		}))
	}
	sub2api := newUpstream("sub2api", map[string]string{
		"/api/v1/settings/public": `{"code":0,"message":"success","data":{"registration_enabled":true,"email_verify_enabled":true}}`,
	})
	newAPI := newUpstream("newapi", map[string]string{
		"/api/status": `{"success":true,"message":"","data":{"system_name":"Upstream","version":"v0.13.4","quota_per_unit":500000}}`,
	})
	unknown := newUpstream("unknown", map[string]string{"/api/status": `<html>console</html>`})
	var messages []string
	feishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		body, _ := io.ReadAll(r.Body)
		if common.Unmarshal(body, &payload) == nil {
			messages = append(messages, payload.Content.Text)
		}
		_, _ = io.WriteString(w, `{"code":0,"msg":"success"}`)
	}))
	common.OptionMapRWMutex.Lock()
	previousOptions := common.OptionMap
	common.OptionMap = map[string]string{balanceMonitorFeishuWebhookOption: feishu.URL}
	common.OptionMapRWMutex.Unlock()
	t.Cleanup(func() {
		sub2api.Close()
		newAPI.Close()
		unknown.Close()
		feishu.Close()
		model.DB = previousDB
		common.OptionMapRWMutex.Lock()
		common.OptionMap = previousOptions
		common.OptionMapRWMutex.Unlock()
		balanceMonitorDiscoverMisses.Range(func(key, _ any) bool {
			balanceMonitorDiscoverMisses.Delete(key)
			return true
		})
	})

	addChannel := func(id int, baseURL string, status int) {
		require.NoError(t, db.Create(&model.Channel{Id: id, Name: fmt.Sprintf("channel %d", id), Key: fmt.Sprintf("sk-channel-%d", id), Status: status, BaseURL: &baseURL}).Error)
	}
	addSite := func(name, baseURL string, channelIds []int) *model.BalanceMonitorSite {
		site := &model.BalanceMonitorSite{Name: name, BaseUrl: baseURL, Kind: model.BalanceMonitorKindSub2API, Unit: "cny", Enabled: true}
		require.NoError(t, site.SetChannelIds(channelIds))
		require.NoError(t, site.Insert())
		return site
	}
	covered := addSite("covered", "https://covered.test", []int{1})
	deleted := addSite("deleted", "https://gone.test", nil)
	require.NoError(t, model.DeleteBalanceMonitorSiteById(deleted.Id))
	accountA := addSite("shared account A", "https://shared.test", nil)
	addSite("shared account B", "https://shared.test/", nil)

	enabled, disabled := common.ChannelStatusEnabled, common.ChannelStatusManuallyDisabled
	addChannel(1, "https://direct.covered.test", enabled)
	addChannel(2, "https://direct.covered.test/v1", enabled) // 和站点已绑定渠道同一个主机
	addChannel(3, "https://image.covered.test", enabled)     // 同一主域名的另一个主机
	addChannel(4, "https://api.gone.test", enabled)          // 管理员删除过的上游
	addChannel(5, sub2api.URL, enabled)
	addChannel(6, sub2api.URL+"/", enabled)
	addChannel(7, newAPI.URL, enabled)
	addChannel(8, unknown.URL, enabled)
	addChannel(9, "http://127.0.0.1:1", disabled)
	addChannel(10, "", enabled)
	addChannel(13, "https://shared.test/v1", enabled) // 同一个主机有两个站点

	added, bound := balanceMonitorDiscover(t.Context())
	assert.Equal(t, 2, added)
	assert.Equal(t, 1, bound)

	stored, err := model.GetBalanceMonitorSiteById(covered.Id)
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, stored.GetChannelIds(), "a new channel on a monitored host is bound to that site, not added again")

	stored, err = model.GetBalanceMonitorSiteById(accountA.Id)
	require.NoError(t, err)
	assert.Empty(t, stored.GetChannelIds(), "a host with two sites is left for the admin to bind")
	for _, domain := range []string{"covered.test", "gone.test", "shared.test"} {
		_, probed := balanceMonitorDiscoverMisses.Load(domain)
		assert.False(t, probed, "%s is monitored or was deleted, so it is never probed", domain)
	}

	sites, err := model.GetBalanceMonitorSites()
	require.NoError(t, err)
	require.Len(t, sites, 5, "only the Sub2API and New API upstreams are added")
	bySite := map[string]*model.BalanceMonitorSite{}
	for _, site := range sites {
		bySite[site.Kind+" "+site.BaseUrl] = site
	}
	sub2apiSite := bySite[model.BalanceMonitorKindSub2API+" "+sub2api.URL]
	require.NotNil(t, sub2apiSite)
	assert.Equal(t, strings.TrimPrefix(sub2api.URL, "http://"), sub2apiSite.Name)
	assert.Equal(t, []int{5, 6}, sub2apiSite.GetChannelIds(), "channels of one upstream share one site")
	assert.Empty(t, sub2apiSite.AccessToken, "a Sub2API site reads its balance with the channel keys and stores no credential")
	assert.True(t, sub2apiSite.Enabled)
	assert.Equal(t, "cny", sub2apiSite.Unit)
	assert.Contains(t, sub2apiSite.Remark, "自动添加：渠道 #5、#6")
	newAPISite := bySite[model.BalanceMonitorKindNewAPI+" "+newAPI.URL]
	require.NotNil(t, newAPISite)
	assert.Equal(t, []int{7}, newAPISite.GetChannelIds())

	require.Len(t, messages, 2)
	assert.Contains(t, messages[0], "自动添加了上游「"+sub2apiSite.Name+"」（Sub2API，渠道 #5、#6）")
	assert.Contains(t, messages[1], "一键获取访问令牌")

	assert.ElementsMatch(t, []string{
		"sub2api /api/v1/settings/public ",
		"newapi /api/v1/settings/public ",
		"newapi /api/status ",
		"unknown /api/v1/settings/public ",
		"unknown /api/status ",
	}, requests, "upstreams are identified with their public endpoints only, never with a channel key")

	_, err = balanceMonitorFetchNewAPI(t.Context(), newAPISite)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "一键获取访问令牌", "a New API site without a credential says how to finish setting it up")

	// 第二轮：新渠道补绑到自动添加的站点；认不出的上游 6 小时内不再探测。
	requests = nil
	addChannel(11, sub2api.URL+"/v1", enabled)
	added, bound = balanceMonitorDiscover(t.Context())
	assert.Equal(t, 0, added)
	assert.Equal(t, 1, bound)
	stored, err = model.GetBalanceMonitorSiteById(sub2apiSite.Id)
	require.NoError(t, err)
	assert.Equal(t, []int{5, 6, 11}, stored.GetChannelIds())
	assert.Empty(t, requests, "monitored upstreams and recently unrecognized ones are not probed again")
	assert.Len(t, messages, 2, "binding a channel to a monitored upstream sends no notice")

	// 任务被取消时停下，不把没探测的上游记成认不出，下一轮照常添加。
	another := newUpstream("another", map[string]string{
		"/api/v1/settings/public": `{"code":0,"message":"success","data":{"registration_enabled":false}}`,
	})
	t.Cleanup(another.Close)
	for id := 20; id < 32; id++ {
		addChannel(id, another.URL, enabled)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	requests = nil
	added, bound = balanceMonitorDiscover(cancelled)
	assert.Zero(t, added)
	assert.Zero(t, bound)
	assert.Empty(t, requests)
	added, _ = balanceMonitorDiscover(t.Context())
	assert.Equal(t, 1, added, "an upstream skipped by a cancelled run is added by the next one")
	sites, err = model.GetBalanceMonitorSites()
	require.NoError(t, err)
	last := sites[len(sites)-1]
	assert.Len(t, last.GetChannelIds(), 12)
	assert.Contains(t, last.Remark, "#20、#21、#22、#23、#24、#25、#26、#27、#28、#29 等 12 个", "a long channel list is shortened to fit the remark column")
}

// 上游用特殊端口（如 http://1.2.3.4:8889）时，端口防护只对渠道自己的上游放行。
func TestBalanceMonitorChannelUpstreamPort(t *testing.T) {
	previousDB := model.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.BalanceMonitorSite{}))
	model.DB = db
	fetchSetting := system_setting.GetFetchSetting()
	previousFetchSetting := *fetchSetting
	// 和线上一样只放行常用端口；测试上游在本机，所以放行内网地址。
	*fetchSetting = system_setting.FetchSetting{
		EnableSSRFProtection: true,
		AllowPrivateIp:       true,
		AllowedPorts:         []string{"80", "443", "8080", "8443"},
	}
	service.InitHttpClient()
	t.Cleanup(func() {
		model.DB = previousDB
		*fetchSetting = previousFetchSetting
	})

	var requests int
	newUpstream := func() *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			switch r.URL.Path {
			case "/api/status":
				_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":500000}}`)
			case "/api/user/self":
				_, _ = io.WriteString(w, `{"success":true,"data":{"quota":5000000}}`)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		return server
	}
	upstream, stranger := newUpstream(), newUpstream()
	baseURL := upstream.URL + "/v1"
	channel := &model.Channel{Id: 1, Name: "channel", Key: "sk-channel", Status: common.ChannelStatusEnabled, BaseURL: &baseURL}
	require.NoError(t, db.Create(channel).Error)

	added, _ := balanceMonitorDiscover(t.Context())
	require.Equal(t, 1, added, "an upstream on an unusual port is identified and added")
	sites, err := model.GetBalanceMonitorSites()
	require.NoError(t, err)
	require.Len(t, sites, 1)
	assert.Equal(t, model.BalanceMonitorKindNewAPI, sites[0].Kind)

	// 余额用完时渠道常被自动停用，这时更要能看到余额。
	require.NoError(t, db.Model(channel).Update("status", common.ChannelStatusAutoDisabled).Error)
	sites[0].AccessToken, sites[0].UserId = "system-token", 1
	result, err := balanceMonitorFetch(t.Context(), sites[0])
	require.NoError(t, err)
	assert.InDelta(t, 10*balanceMonitorCNYRate(), result.Balance, 0.01)

	requests = 0
	_, err = balanceMonitorFetch(t.Context(), &model.BalanceMonitorSite{BaseUrl: stranger.URL, Kind: model.BalanceMonitorKindNewAPI, AccessToken: "system-token", UserId: 1})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not allowed", "a port no channel uses stays blocked")
	assert.Zero(t, requests)
}

func TestBalanceMonitorSiteRechargePrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousDB, previousLogDB := model.DB, model.LOG_DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.BalanceMonitorSite{}, &model.BalanceMonitorSnapshot{}, &model.User{}, &model.Log{}, &model.AuditLog{}))
	model.DB, model.LOG_DB = db, db
	previousRedisEnabled := common.RedisEnabled
	common.RedisEnabled = false
	fetchSetting := system_setting.GetFetchSetting()
	previousFetchSetting := *fetchSetting
	fetchSetting.EnableSSRFProtection = false
	service.InitHttpClient()
	t.Cleanup(func() {
		model.DB, model.LOG_DB = previousDB, previousLogDB
		common.RedisEnabled = previousRedisEnabled
		*fetchSetting = previousFetchSetting
	})

	// 上游账户里有 2000 美元；onFetch 在查余额期间执行，用来模拟管理员这时改价。
	var onFetch func()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/status":
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":500000}}`)
		case "/api/user/self":
			if onFetch != nil {
				onFetch()
			}
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota":1000000000}}`)
		case "/v1/usage":
			_, _ = io.WriteString(w, `{"balance":2000,"mode":"unrestricted"}`)
		}
	}))
	t.Cleanup(upstream.Close)

	save := func(site *model.BalanceMonitorSite, extra string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(site.Id)}}
		body := fmt.Sprintf(`{"name":%q,"base_url":%q,"kind":%q,"unit":%q%s}`, site.Name, site.BaseUrl, site.Kind, site.Unit, extra)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/balance-monitor/sites/1", strings.NewReader(body))
		UpdateBalanceMonitorSite(c)
		return recorder
	}
	sample := func(id int) float64 {
		site, err := model.GetBalanceMonitorSiteById(id)
		require.NoError(t, err)
		snapshot := balanceMonitorSampleSite(t.Context(), site)
		require.True(t, snapshot.Ok, snapshot.Error)
		return snapshot.Balance
	}

	site := &model.BalanceMonitorSite{Name: "newapi", BaseUrl: upstream.URL, Kind: model.BalanceMonitorKindNewAPI, Unit: "cny", AccessToken: "token", UserId: 1, Enabled: true}
	require.NoError(t, site.Insert())
	siteRate := balanceMonitorCNYRate()
	assert.InDelta(t, 2000*siteRate, sample(site.Id), 0.01, "without a recharge price the site rate applies")

	require.Contains(t, save(site, `,"cny_per_usd":3`).Body.String(), `"cny_per_usd":3`)
	latest, err := model.GetBalanceMonitorLatestSnapshots([]int{site.Id})
	require.NoError(t, err)
	assert.InDelta(t, 6000, latest[site.Id].Balance, 0.01, "the balance on the card is corrected at once")
	assert.InDelta(t, 6000, sample(site.Id), 0.01)

	save(site, `,"channel_ids":[]`)
	assert.InDelta(t, 6000, sample(site.Id), 0.01, "binding channels does not reset the recharge price")

	for _, invalid := range []string{"-1", "1001"} {
		assert.Contains(t, save(site, `,"cny_per_usd":`+invalid).Body.String(), `"success":false`)
	}
	assert.InDelta(t, 6000, sample(site.Id), 0.01, "an invalid price is rejected")

	onFetch = func() {
		onFetch = nil
		save(site, `,"cny_per_usd":4`)
	}
	assert.InDelta(t, 8000, sample(site.Id), 0.01, "a sample in flight during the change is stored at the new price")
	spend, err := model.GetBalanceMonitorSpend(site.Id, 0, common.GetTimestamp())
	require.NoError(t, err)
	assert.Zero(t, spend.Spend, "changing the price is not a cost")
	assert.Zero(t, spend.TopUp, "changing the price is not a top-up")

	save(site, `,"cny_per_usd":0`)
	assert.InDelta(t, 2000*siteRate, sample(site.Id), 0.01, "0 goes back to the site rate")

	sub2api := &model.BalanceMonitorSite{Name: "sub2api", BaseUrl: upstream.URL, Kind: model.BalanceMonitorKindSub2API, Unit: "usd", CnyPerUsd: 3, AccessToken: "sk-key", Enabled: true}
	require.NoError(t, sub2api.Insert())
	assert.InDelta(t, 6000, sample(sub2api.Id), 0.01, "a USD balance uses the recharge price")
	sub2api.Unit = "cny"
	save(sub2api, "")
	assert.InDelta(t, 2000, sample(sub2api.Id), 0.01, "a CNY balance is not converted")
}
