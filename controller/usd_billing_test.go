package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUSDAccountHTTP(t *testing.T) {
	// Use an isolated in-memory fixture, not a configured server or merchant.
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	db := setupManageUserTestDB(t)
	t.Cleanup(service.PreserveUSDBilling())
	require.NoError(t, db.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}, &model.USDUsage{}, &model.USDUsageCursor{}, &model.Token{}, &model.Channel{}, &model.UserSubscription{}))
	const user = 501
	const legacy = 502
	const legacyQuota = 50 * relaycommon.USDQuotaPerUnit
	for _, id := range []int{user, legacy} {
		require.NoError(t, db.Create(&model.User{Id: id, AffCode: fmt.Sprint(id), Username: fmt.Sprintf("fixture%d", id), Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default", Quota: legacyQuota}).Error)
	}
	token := model.Token{Id: 61, UserId: user, Key: "usd-local-fixture", Name: "fixture", Group: "default", RemainQuota: 60 * relaycommon.USDQuotaPerUnit, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&token).Error)
	legacyToken := model.Token{Id: 62, UserId: legacy, Key: "legacy-local-fixture", Name: "legacy", Group: "default", RemainQuota: legacyQuota, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&legacyToken).Error)
	origBatch, origCount, origStats, origExport := common.BatchUpdateEnabled, constant.CountToken, common.DisplayTokenStatEnabled, common.DataExportEnabled
	common.BatchUpdateEnabled, constant.CountToken, common.DisplayTokenStatEnabled, common.DataExportEnabled = false, false, false, false
	t.Cleanup(func() {
		common.BatchUpdateEnabled, constant.CountToken, common.DisplayTokenStatEnabled, common.DataExportEnabled = origBatch, origCount, origStats, origExport
		require.NoError(t, db.Where("user_id = ?", user).Delete(&model.USDAccount{}).Error)
		require.NoError(t, service.InitUSDBilling(""))
	})
	path := filepath.Join(t.TempDir(), "catalog.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"status":"approved","currency":"USD","version":"fixture","models":{"gpt-4o":"tier(\"base\", p * 10 + c * 30)"}}`), 0600))
	var calls atomic.Int32
	var badResponse atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if badResponse.Load() || r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(400)
			return
		}
		var payload struct {
			Model string `json:"model"`
		}
		if common.DecodeJsonBody(r.Body, &payload) != nil || payload.Model == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"fixture","model":%q,"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100000,"completion_tokens":100000,"total_tokens":200000}}`, payload.Model)
	}))
	defer upstream.Close()
	service.InitHttpClient()
	url := upstream.URL
	channel := &model.Channel{Id: 71, Name: "local-loopback", Type: constant.ChannelTypeOpenAI, Key: "fixture", Status: common.ChannelStatusEnabled, BaseURL: &url, Models: "gpt-4o", Group: "default"}
	require.NoError(t, db.Create(channel).Error)
	router := gin.New()
	role, id := common.RoleRootUser, 999
	router.Use(func(c *gin.Context) {
		c.Set("id", id)
		c.Set("role", role)
		c.Set(common.RequestIdKey, common.NewRequestId())
		c.Next()
	})
	router.PUT("/api/user/:id/usd", SetUSDBilling)
	router.PUT("/api/user/:id/usd/prepare", PrepareUSDBilling)
	router.POST("/api/user/:id/usd/activate", ActivateUSDBilling)
	router.GET("/api/user/:id/usd", GetUSDBilling)
	router.POST("/api/user/:id/usd/credit", CreditUSDBilling)
	router.GET("/api/user/self/usd", GetUSDBilling)
	router.GET("/api/user/", GetAllUsers)
	router.GET("/api/user/search", SearchUsers)
	router.GET("/api/user/self", GetSelf)
	router.GET("/api/user/:id", GetUser)
	router.GET("/api/log/stat", GetLogsStat)
	router.GET("/api/token/", GetAllTokens)
	router.GET("/api/token/search", SearchTokens)
	router.GET("/api/token/:id", GetToken)
	router.GET("/api/usage/token/", GetTokenUsage)
	router.GET("/subscription", GetSubscription)
	router.GET("/usage", GetUsage)
	router.POST("/voucher", RequireLegacyWallet, func(c *gin.Context) { c.Status(http.StatusNoContent) })
	fixtureModel := "gpt-4o"
	router.POST("/v1/chat/completions", func(c *gin.Context) {
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
		common.SetContextKey(c, constant.ContextKeyUserGroup, "default")
		selected := &token
		if c.GetInt("id") == legacy {
			selected = &legacyToken
		}
		require.NoError(t, middleware.SetupContextForToken(c, selected))
		require.Nil(t, middleware.SetupContextForSelectedChannel(c, channel, fixtureModel))
		Relay(c, types.RelayFormatOpenAI)
	})
	send := func(method, route, body string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, route, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}
	const endpoint = "/api/user/501/usd"
	const prepare = endpoint + "/prepare"
	const activate = endpoint + "/activate"
	const enroll = `{"version":0,"rates":{"default":2500}}`
	const payment = `{"amount":"10.00","receipt":"synthetic-order-1"}`
	// Old customer under the same model/group keeps exactly the same quote.
	legacyPrice := func() int {
		t.Helper()
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		info := &relaycommon.RelayInfo{UserId: legacy, OriginModelName: "gpt-4o", UsingGroup: "default", UserGroup: "default"}
		require.NoError(t, service.PrepareUSDProfile(ctx, info))
		require.Nil(t, info.USD)
		p, err := helper.ModelPriceHelper(ctx, info, 100000, &types.TokenCountMeta{})
		require.NoError(t, err)
		require.Positive(t, p.QuotaToPreConsume)
		return p.QuotaToPreConsume
	}
	saved := map[string]string{}
	require.NoError(t, config.GlobalConfig.SaveToDB(func(k, v string) error { saved[k] = v; return nil }))
	t.Cleanup(func() { require.NoError(t, config.GlobalConfig.LoadFromDB(saved)) })
	// Retail pricing was already converted. USD must ignore it, not discount it.
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": `{"gpt-4o":"tiered_expr"}`,
		"billing_setting.billing_expr": `{"gpt-4o":"tier(\"retail\", p * 70 + c * 210)"}`,
	}))
	before := legacyPrice()
	send("PUT", prepare, enroll, 404)
	send("POST", activate, `{"version":1}`, 404)
	require.NoError(t, service.InitUSDBilling(path))
	role = common.RoleCommonUser
	send("PUT", prepare, enroll, 403)
	send("POST", activate, `{"version":1}`, 403)
	send("POST", endpoint+"/credit", payment, 403)
	role = common.RoleRootUser
	send("PUT", prepare, `{"version":0,"rates":{"default":0}}`, 400)
	send("PUT", prepare, `{"version":0,"rates":{"unapproved":2000}}`, 400)
	send("PUT", prepare, `{"version":0,"rates":{"default":10000,"default":10}}`, 400)
	send("PUT", prepare, `{"version":0,"rates":{}}`, 400)
	// Saving rates on a customer who is not in USD must never enroll them.
	send("PUT", endpoint, enroll, 409)
	send("POST", activate, `{"version":0}`, 400)
	send("POST", endpoint+"/credit", payment, 409)
	send("PUT", prepare, `{"version":0,"rates":{"default":5000}}`, 200)
	send("PUT", prepare, enroll, 409)
	send("PUT", prepare, `{"version":1,"rates":{"default":2500}}`, 200)
	send("PUT", endpoint, `{"version":2,"rates":{"default":2500}}`, 409)
	// An unfunded switch would reject every request of the customer.
	send("POST", activate, `{"version":2}`, 409)
	for _, bad := range []string{"0", "-0.01", "0.001", "1e6", "1000000.01"} {
		send("POST", endpoint+"/credit", fmt.Sprintf(`{"amount":%q,"receipt":"test-123"}`, bad), 400)
	}
	send("POST", endpoint+"/credit", `{"amount":"20","amount":"10","receipt":"synthetic-order-1"}`, 400)
	send("POST", endpoint+"/credit", `{"amount":"10","receipt":"synthetic-order-1","rate":0.05}`, 400)
	send("POST", endpoint+"/credit", payment, 200)
	send("POST", endpoint+"/credit", payment, 200)
	send("POST", endpoint+"/credit", strings.Replace(payment, "10.00", "12", 1), 409)
	require.Equal(t, before, legacyPrice())
	prepared := send("GET", endpoint, "", 200)
	for _, want := range []string{`"enabled":false`, `"prepared":true`, `"version":2`, `"balance":"10"`, `"default":2500`, "synthetic-order-1"} {
		require.Contains(t, prepared, want)
	}
	// Until the switch the customer keeps the original wallet in every way and
	// is not told about the pending rates or credit.
	const request = `{"model":"gpt-4o","messages":[{"role":"user","content":"test"}]}`
	role, id = common.RoleCommonUser, user
	send("POST", "/voucher", "{}", 204)
	self := send("GET", "/api/user/self/usd", "", 200)
	require.Contains(t, self, `"enabled":false`)
	require.NotContains(t, self, "prepared")
	require.NotContains(t, self, "synthetic-order")
	require.NotContains(t, self, "2500")
	require.Contains(t, send("POST", "/v1/chat/completions", request, 200), "done")
	require.EqualValues(t, 1, calls.Load())
	spentBefore := 28 * int(common.QuotaPerUnit)
	u, err := model.GetUserById(user, false)
	require.NoError(t, err)
	require.Equal(t, legacyQuota-spentBefore, u.Quota)
	account, err := model.GetUSDAccount(user)
	require.NoError(t, err)
	require.Nil(t, account)
	role, id = common.RoleRootUser, 999
	send("POST", activate, `{"version":1}`, 409)
	send("POST", activate, `{"version":2}`, 200)
	send("POST", activate, `{"version":2}`, 409)
	send("PUT", prepare, `{"version":0,"rates":{"default":2500}}`, 409)
	require.Contains(t, send("GET", endpoint, "", 200), `"enabled":true`)
	role, id = common.RoleCommonUser, legacy
	send("POST", "/voucher", "{}", 204)
	require.NotContains(t, send("GET", "/api/user/self/usd", "", 200), "synthetic-order")
	role, id = common.RoleCommonUser, user
	send("POST", "/voucher", "{}", 403)
	require.Contains(t, send("GET", "/api/user/self/usd", "", 200), `"balance":"10"`)
	send("GET", "/api/user/502/usd", "", 403)
	require.Contains(t, send("POST", "/v1/chat/completions", request, 200), "done")
	require.EqualValues(t, 2, calls.Load())
	account, err = model.GetUSDAccount(user)
	require.NoError(t, err)
	// 100k input at $10/M + 100k output at $30/M = $4. Pay 25% once.
	require.EqualValues(t, 9*relaycommon.USDQuotaPerUnit, account.Balance)
	require.Zero(t, account.Held)
	require.Contains(t, send("GET", "/subscription", "", 200), `"hard_limit_usd":10`)
	require.Contains(t, send("GET", "/usage", "", 200), `"total_usage":100`)
	common.DisplayTokenStatEnabled = true
	ctxBody := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(ctxBody)
	ctx.Set("id", user)
	ctx.Set("token_id", token.Id)
	require.True(t, answerUSDBilling(ctx, true))
	require.Contains(t, ctxBody.Body.String(), `"total_usage":100`)
	require.Contains(t, send("GET", "/api/user/self/usd?limit=1", "", 200), `"has_more":true`)
	require.Contains(t, send("GET", "/api/user/self/usd?limit=1", "", 200), `"list_usd":"4"`)
	u, err = model.GetUserById(user, false)
	require.NoError(t, err)
	require.Equal(t, legacyQuota-spentBefore, u.Quota)
	require.Equal(t, spentBefore, u.UsedQuota)
	// The USD wallet shows up wherever the original wallet does, and only for
	// the customer who has one.
	const wallet = `"usd_billing":true,"usd_balance":"9","usd_used":"1"`
	self = send("GET", "/api/user/self", "", 200)
	require.Contains(t, self, `"usd_balance":"9"`)
	require.Contains(t, self, `"usd_used":"1"`)
	role, id = common.RoleRootUser, 999
	require.Contains(t, send("GET", "/api/user/501", "", 200), wallet)
	require.NotContains(t, send("GET", "/api/user/502", "", 200), "usd_")
	for _, list := range []string{"/api/user/", "/api/user/search?keyword=fixture"} {
		users := send("GET", list, "", 200)
		require.Contains(t, users, `"username":"fixture502"`)
		require.Equal(t, 1, strings.Count(users, wallet), users)
	}
	require.Contains(t, send("GET", "/api/log/stat", "", 200), `"usd_used":"1"`)
	// Rollback checks need the open holds. Counting them reads every charge, so
	// nobody else gets them, whether or not they ask.
	require.Contains(t, send("GET", endpoint+"?open_reservations=true", "", 200), `"open_reservations":0`)
	require.NotContains(t, send("GET", endpoint, "", 200), "open_reservations")
	role, id = common.RoleCommonUser, user
	require.NotContains(t, send("GET", "/api/user/self/usd?open_reservations=true", "", 200), "open_reservations")
	// Top-ups can be listed apart from the charges that bury them.
	send("GET", "/api/user/self/usd?kind=settle", "", 400)
	topUps := send("GET", "/api/user/self/usd?kind=credit&limit=1", "", 200)
	require.Contains(t, topUps, `"has_more":false`)
	require.Contains(t, topUps, `"reference":"synthetic-order-1"`)
	require.NotContains(t, topUps, `"kind":"settle"`)
	// A key reports its USD charges apart from used_quota, which also holds the
	// site currency spent before the switch.
	for _, route := range []string{"/api/token/", "/api/token/search?keyword=" + token.Name, fmt.Sprintf("/api/token/%d", token.Id)} {
		require.Contains(t, send("GET", route, "", 200), `"used_usd_units":500000`, route)
	}
	// Tools that hold only the key see the same amounts, and the USD wallet when
	// the key may show it. The key's own budget is untouched by the wallet.
	require.NoError(t, db.Model(&model.Token{}).Where("id IN ?", []int{token.Id, legacyToken.Id}).Update("allow_user_quota_query", true).Error)
	keyUsage := func(key string) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/usage/token/", nil)
		req.Header.Set("Authorization", "Bearer sk-"+key)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	usage := keyUsage(token.Key)
	require.Contains(t, usage, `"billing_currency":"USD"`)
	require.Contains(t, usage, `"total_used":500000,"unlimited_quota"`)
	require.Contains(t, usage, `"user_quota":{"total_available":4500000,"total_used":500000}`)
	legacyUsage := keyUsage(legacyToken.Key)
	require.NotContains(t, legacyUsage, "billing_currency")
	require.Contains(t, legacyUsage, fmt.Sprintf(`"user_quota":{"total_available":%d,`, legacyQuota))
	id = legacy
	require.NotContains(t, send("GET", "/api/token/", "", 200), "used_usd_units")
	id = user
	// Send the identical payload through the same mock with no USD enrollment.
	// The other customer still pays the retail $28 equivalent (no 25% rate).
	id = legacy
	require.Contains(t, send("POST", "/v1/chat/completions", request, 200), "done")
	oldUser, err := model.GetUserById(legacy, false)
	require.NoError(t, err)
	require.Equal(t, legacyQuota-28*int(common.QuotaPerUnit), oldUser.Quota)
	oldAccount, err := model.GetUSDAccount(legacy)
	require.NoError(t, err)
	require.Nil(t, oldAccount)
	id = user
	// A provider rejection must close a hold without deducting either wallet.
	badResponse.Store(true)
	send("POST", "/v1/chat/completions", request, 400)
	badResponse.Store(false)
	afterReject, err := model.GetUSDAccount(user)
	require.NoError(t, err)
	require.Equal(t, account.Balance, afterReject.Balance)
	require.Zero(t, afterReject.Held)
	rows, err := model.ListUSDEntries(user, "", 0, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "refund", rows[0].Kind)
	// Same 100k input and 100k output for each family, using the standard
	// catalog through the actual relay, not the fixture's price resolver.
	require.NoError(t, service.InitUSDBilling("../usd-billing.standard.json"))
	// A different price book, even with a matching model name, is not an authorization.
	oldCalls := calls.Load()
	send("POST", "/v1/chat/completions", request, 403)
	require.Equal(t, oldCalls, calls.Load())
	role, id = common.RoleRootUser, 999
	send("PUT", endpoint, `{"version":2,"rates":{"default":2500}}`, 200)
	role, id = common.RoleCommonUser, user
	for _, price := range []struct{ model, original, charged string }{
		{"claude-opus-4-8", "3", "0.75"},
		{"gpt-6.3-astra", "4.8", "1.2"},
		{"gemini-3.5-flash-lite", "0.28", "0.07"},
	} {
		fixtureModel = price.model
		reply := send("POST", "/v1/chat/completions", strings.Replace(request, "gpt-4o", price.model, 1), 200)
		require.Contains(t, reply, "done")
		tx, err := model.ListUSDEntries(user, "", 0, 1)
		require.NoError(t, err)
		require.Len(t, tx, 1)
		require.Equal(t, "settle", tx[0].Kind)
		require.Equal(t, price.model, tx[0].Model)
		require.Equal(t, price.original, tx[0].ListUSD)
		require.Equal(t, price.charged, formatUSD(tx[0].Amount))
		require.Equal(t, 2500, tx[0].RateBPS)
		t.Logf("USD mock: %s list=%s share=25%% debit=%s", price.model, tx[0].ListUSD, formatUSD(tx[0].Amount))
	}
	require.Equal(t, before, legacyPrice())
	// Missing catalog entries and disabled groups stop before sending.
	attempts := calls.Load()
	require.Greater(t, attempts, int32(2))
	fixtureModel = "not-in-catalog"
	send("POST", "/v1/chat/completions", strings.Replace(request, "gpt-4o", fixtureModel, 1), 400)
	require.Equal(t, attempts, calls.Load())
	fixtureModel = "gpt-4o"
	ctx.Request = httptest.NewRequest("POST", "/v1/videos", nil)
	require.Error(t, service.CheckUSDRoute(ctx, user))
	require.NoError(t, service.CheckUSDRoute(ctx, legacy))
	role, id = common.RoleRootUser, 999
	send("PUT", endpoint, `{"version":3,"rates":{}}`, 200)
	role, id = common.RoleCommonUser, user
	send("POST", "/v1/chat/completions", request, 403)
	require.Equal(t, attempts, calls.Load())
	require.NoError(t, service.InitUSDBilling(""))
	require.True(t, service.USDBillingReadOnly())
	require.Contains(t, send("GET", "/api/user/self/usd", "", 200), `"balance":"6.98"`)
	send("POST", "/v1/chat/completions", request, 403)
	require.Equal(t, before, legacyPrice())
}
