package controller

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUSDRepriceHTTP(t *testing.T) {
	t.Setenv("TEST_MANAGE_USER_DIALECT", "sqlite")
	db := setupManageUserTestDB(t)
	t.Cleanup(service.PreserveUSDBilling())
	require.NoError(t, db.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}, &model.USDUsage{}, &model.USDUsageCursor{}, &model.USDReprice{}, &model.USDRepriceItem{}, &model.Token{}, &model.Channel{}))
	const user, at = 501, int64(1_700_002_800)
	require.NoError(t, db.Create(&model.User{Id: user, AffCode: "dollar", Username: "dollar", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, Group: "default"}).Error)
	require.NoError(t, db.Create(&model.USDAccount{UserID: user, Rates: map[string]int{"default": 2512}, Version: 1, PriceVersion: "book"}).Error)
	require.NoError(t, model.CreditUSD(user, 5_000_000, "receipt-1"))
	quote := model.USDQuote{Group: "default", Model: "m1", RateBPS: 2512, Version: 1, PriceVersion: "book"}
	require.NoError(t, model.StartUSD(user, "req-a", 200_000, quote))
	_, err := model.SettleUSD(user, "req-a", 125_600, quote, "1")
	require.NoError(t, err)
	require.NoError(t, db.Model(&model.USDEntry{}).Where("reference = ?", "req-a").Update("created_at", at).Error)
	require.NoError(t, model.SetUSDRates(user, 1, map[string]int{"default": 2703}, "book"))
	require.NoError(t, service.InitUSDBilling(""))
	require.NoError(t, db.Create(&model.USDUsageCursor{ID: 1, CollectedUntil: at + 7200}).Error)

	router := gin.New()
	role := common.RoleRootUser
	router.Use(func(c *gin.Context) { c.Set("id", 999); c.Set("role", role) })
	router.GET("/api/user/:id/usd/reprices", ListUSDReprices)
	router.GET("/api/user/:id/usd/reprices/preview", PreviewUSDReprice)
	router.POST("/api/user/:id/usd/reprices", StartUSDReprice)
	router.POST("/api/user/:id/usd/reprices/:reprice_id/restore", RestoreUSDReprice)
	router.GET("/api/user/:id/usd", GetUSDBilling)
	const path = "/api/user/501/usd/reprices"
	send := func(method, route, body string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, route, strings.NewReader(body)))
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}
	waitFor := func(status string) string {
		t.Helper()
		var list string
		require.Eventually(t, func() bool {
			list = send("GET", path, "", 200)
			return strings.Contains(list, `"status":"`+status+`"`)
		}, 10*time.Second, 10*time.Millisecond)
		return list
	}

	assert.Contains(t, send("GET", path, "", 200), `"data":[]`)
	preview := send("GET", path+"/preview", "", 200)
	assert.JSONEq(t, fmt.Sprintf(`{"success":true,"message":"","data":{"since":0,"until":%d,"version":2,"entries":1,"skipped":0,
		"charged":"0.2512","corrected":"0.2703","difference":"0.0191",
		"groups":[{"group":"default","old_rate_bps":2512,"new_rate_bps":2703,"entries":1,"charged":"0.2512","corrected":"0.2703","difference":"0.0191"}]}}`, at+7200-600), preview)
	confirm := func(difference string) string {
		return fmt.Sprintf(`{"since":0,"until":%d,"version":2,"entries":1,"difference":%q}`, at+7200-600, difference)
	}
	for _, query := range []string{"?since=x", "?since=-1", "?since=9&until=9"} {
		send("GET", path+"/preview"+query, "", 400)
	}
	for _, difference := range []string{"", "x", "1e999999999", "0.0000001", "99999999999"} {
		send("POST", path, confirm(difference), 400)
	}
	send("POST", path, strings.Replace(confirm("0.0191"), `"version":2`, `"version":2,"version":1`, 1), 400)
	assert.Contains(t, send("POST", path, confirm("0.0192"), 409), "Preview again")
	role = common.RoleCommonUser
	send("GET", path, "", 403)
	send("GET", path+"/preview", "", 403)
	send("POST", path, confirm("0.0191"), 403)
	send("POST", path+"/1/restore", "", 403)
	role = common.RoleRootUser
	require.NoError(t, db.Model(&model.USDAccount{}).Where("user_id = ?", user).Update("balance", 1).Error)
	assert.Contains(t, send("POST", path, confirm("0.0191"), 409), "does not cover")
	require.NoError(t, db.Model(&model.USDAccount{}).Where("user_id = ?", user).Update("balance", 5_000_000-125_600).Error)

	send("POST", path, confirm("0.0191"), 200)
	assert.Contains(t, waitFor(model.USDRepriceApplied), `"rewritten":1`)
	send("POST", path, confirm("0.0191"), 409)
	ledger := send("GET", "/api/user/501/usd", "", 200)
	assert.Contains(t, ledger, `"balance":"9.7297"`)
	assert.Contains(t, ledger, `"kind":"reprice"`)
	assert.Contains(t, ledger, `"delta":"-0.0191"`)

	send("POST", path+"/x/restore", "", 400)
	send("POST", path+"/2/restore", "", 409)
	send("POST", path+"/1/restore", "", 200)
	waitFor(model.USDRepriceRestored)
	assert.Contains(t, send("GET", "/api/user/501/usd", "", 200), `"balance":"9.7488"`)
	assert.Contains(t, send("GET", path+"/preview", "", 200), `"difference":"0.0191"`)
}
