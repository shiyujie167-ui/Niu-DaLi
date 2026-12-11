package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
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

func TestBalanceMonitorLoginNewAPI(t *testing.T) {
	tests := []struct {
		name      string
		login     string
		wantToken string
		wantUser  int
		wantErr   string
	}{
		{
			name:      "a signed-in account gets a newly generated access token",
			login:     `{"success":true,"message":"","data":{"id":42,"username":"ops"}}`,
			wantToken: "generated-token",
			wantUser:  42,
		},
		{
			name:    "a wrong password reports the upstream's message",
			login:   `{"success":false,"message":"用户名或密码错误，或用户已被封禁"}`,
			wantErr: "上游登录失败：用户名或密码错误，或用户已被封禁",
		},
		{
			name:    "an account with two-factor authentication is refused",
			login:   `{"success":true,"message":"请输入两步验证码","data":{"require_2fa":true}}`,
			wantErr: "两步验证",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var loginBody, tokenCookie, tokenUser string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/user/login":
					body, _ := io.ReadAll(r.Body)
					loginBody = string(body)
					http.SetCookie(w, &http.Cookie{Name: "session", Value: "s1", HttpOnly: true})
					_, _ = io.WriteString(w, tt.login)
				case "/api/user/token":
					tokenCookie = r.Header.Get("Cookie")
					tokenUser = r.Header.Get("New-Api-User")
					_, _ = io.WriteString(w, `{"success":true,"message":"","data":"generated-token"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)

			token, userId, err := balanceMonitorLoginNewAPI(t.Context(), server.URL, "ops", "secret-pass")

			assert.JSONEq(t, `{"username":"ops","password":"secret-pass"}`, loginBody)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				assert.NotContains(t, err.Error(), "secret-pass")
				assert.Empty(t, tokenUser, "no access token is generated after a failed sign-in")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantToken, token)
			assert.Equal(t, tt.wantUser, userId)
			assert.Equal(t, "session=s1", tokenCookie)
			assert.Equal(t, "42", tokenUser)
		})
	}
}

func TestBalanceMonitorFetchSub2API(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v1/usage" && r.Header.Get("Authorization") == "Bearer sk-test" {
			_, _ = io.WriteString(w, `{"isValid":true,"remaining":12.5,"unit":"USD"}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	t.Run("api key goes straight to usage", func(t *testing.T) {
		paths = nil
		site := &model.BalanceMonitorSite{BaseUrl: server.URL, Kind: model.BalanceMonitorKindSub2API, Unit: "CNY", AccessToken: "sk-test"}
		result, err := balanceMonitorFetchSub2API(t.Context(), site)
		require.NoError(t, err)
		assert.Equal(t, 12.5, result.Balance)
		assert.Equal(t, []string{"/v1/usage"}, paths)
	})

	t.Run("expired session token asks for an api key", func(t *testing.T) {
		paths = nil
		site := &model.BalanceMonitorSite{BaseUrl: server.URL, Kind: model.BalanceMonitorKindSub2API, Unit: "CNY", AccessToken: "eyJexpired.jwt.token"}
		_, err := balanceMonitorFetchSub2API(t.Context(), site)
		assert.ErrorIs(t, err, errBalanceMonitorSub2APISessionExpired)
		assert.Equal(t, []string{"/api/v1/auth/me"}, paths)
	})
}
