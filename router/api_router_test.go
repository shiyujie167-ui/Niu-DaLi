package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSessionRefreshLimitIsSeparateFromSignIn(t *testing.T) {
	previousEnable, previousNum, previousDuration := common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration
	previousRedisEnabled, previousRDB := common.RedisEnabled, common.RDB
	t.Cleanup(func() {
		common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = previousEnable, previousNum, previousDuration
		common.RedisEnabled, common.RDB = previousRedisEnabled, previousRDB
	})
	common.CriticalRateLimitEnable, common.CriticalRateLimitNum, common.CriticalRateLimitDuration = true, 2, 60

	for _, store := range []struct {
		name         string
		redisEnabled bool
		sharedIP     string
		otherIP      string
	}{
		{"redis", true, "192.0.2.80:1", "192.0.2.81:1"},
		{"memory", false, "192.0.2.82:1", "192.0.2.83:1"},
	} {
		t.Run(store.name, func(t *testing.T) {
			setupRelayRouterTestDB(t)
			require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}))
			common.RedisEnabled, common.RDB = store.redisEnabled, nil
			if store.redisEnabled {
				common.RDB = redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
				t.Cleanup(func() { _ = common.RDB.Close() })
			}
			engine := gin.New()
			require.NoError(t, engine.SetTrustedProxies(nil))
			SetApiRouter(engine)

			request := func(path, remoteAddr, refreshToken string) int {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"username":"nobody","password":"wrong-password"}`))
				req.RemoteAddr = remoteAddr
				if refreshToken != "" {
					req.AddCookie(&http.Cookie{Name: service.RefreshCookieName, Value: refreshToken})
				}
				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, req)
				return recorder.Code
			}
			const refresh, signIn = "/api/user/auth/refresh", "/api/user/login"

			reloading := uuid.NewString() + ".secret"
			assert.Equal(t, http.StatusUnauthorized, request(refresh, store.sharedIP, reloading))
			assert.Equal(t, http.StatusUnauthorized, request(refresh, store.sharedIP, reloading))
			assert.Equal(t, http.StatusTooManyRequests, request(refresh, store.sharedIP, reloading), "a page that keeps reloading is limited")
			assert.Equal(t, http.StatusUnauthorized, request(refresh, store.otherIP, reloading), "another IP cannot use up the refreshes of a session")

			user := model.User{Username: "refresh-" + store.name, AffCode: "refresh-" + store.name, Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled}
			require.NoError(t, model.DB.Create(&user).Error)
			bundle, err := service.CreateLoginSession(user.Id, "password", "", "")
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, request(refresh, store.sharedIP, bundle.RefreshToken), "another session behind the same IP still refreshes")

			assert.Equal(t, http.StatusUnauthorized, request(refresh, store.sharedIP, ""))
			assert.Equal(t, http.StatusUnauthorized, request(refresh, store.sharedIP, "malformed-1"))
			assert.Equal(t, http.StatusTooManyRequests, request(refresh, store.sharedIP, "malformed-2"), "malformed tokens cannot each get a counter")

			assert.Equal(t, http.StatusOK, request(signIn, store.sharedIP, ""), "sign-in is still possible behind the same IP")
			assert.Equal(t, http.StatusOK, request(signIn, store.sharedIP, ""))
			assert.Equal(t, http.StatusTooManyRequests, request(signIn, store.sharedIP, ""), "password guessing is limited as before")
		})
	}
}
