package controller

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
