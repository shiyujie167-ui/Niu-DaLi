package service

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestUSDBillingSession(t *testing.T) {
	const userID, tokenID, subID = 711, 712, 713
	const legacy = 10_000_000
	truncate(t)
	require.NoError(t, model.DB.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}))
	t.Cleanup(func() {
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDEntry{}).Error)
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDAccount{}).Error)
	})
	seedUser(t, userID, legacy)
	seedToken(t, tokenID, userID, "usd-session", legacy)
	seedSubscription(t, subID, userID, legacy, 5)
	rates := map[string]int{"initial": 8000, "cheaper": 6000, "same-rate": 6000}
	require.NoError(t, model.PrepareUSDAccount(userID, 0, rates, "p1"))
	require.NoError(t, model.CreditUSD(userID, 100, "fund"))
	require.NoError(t, model.ActivateUSDAccount(userID, 1, "p1"))
	setting := operation_setting.GetQuotaSetting()
	oldTrust := setting.TrustQuotaUSD
	t.Cleanup(func() { setting.TrustQuotaUSD = oldTrust })
	setting.TrustQuotaUSD = 1
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	ctx.Set("token_quota", legacy)

	request := func(ref string) *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			UserId: userID, TokenId: tokenID, TokenKey: "usd-session", RequestId: ref,
			OriginModelName: "alias", BillingModelName: "priced", UsingGroup: "initial",
			UserSetting: dto.UserSetting{BillingPreference: "subscription_only"},
			USD:         &relaycommon.USDPricing{Version: 1, Rates: rates, RateBPS: 8000, PriceVersion: "p1"},
		}
	}
	assertFunds := func(balance, held int64, tokenUsed int) {
		t.Helper()
		account, err := model.GetUSDAccount(userID)
		require.NoError(t, err)
		require.NotNil(t, account)
		assert.Equal(t, balance, account.Balance)
		assert.Equal(t, held, account.Held)
		assert.Equal(t, tokenUsed, getTokenUsedQuota(t, tokenID))
		assert.Equal(t, legacy-tokenUsed, getTokenRemainQuota(t, tokenID))
		assert.Equal(t, legacy, getUserQuota(t, userID))
		assert.Equal(t, int64(5), getSubscriptionUsed(t, subID))
	}

	// No session, insufficient USD and a rejected token must all fail closed.
	assert.Error(t, SettleBilling(ctx, request("missing"), 7))
	for _, tc := range []struct {
		quota int
		code  types.ErrorCode
	}{
		{101, types.ErrorCodeInsufficientUserQuota},
		{legacy + 1, types.ErrorCodePreConsumeTokenQuotaFailed},
	} {
		info := request("blocked")
		info.UserSetting.BillingPreference = "wallet_first"
		apiErr := PreConsumeBilling(ctx, tc.quota, info)
		require.NotNil(t, apiErr)
		assert.Equal(t, tc.code, apiErr.GetErrorCode())
		assert.Nil(t, info.Billing)
		assertFunds(100, 0, 0)
	}

	info := request("failed")
	info.UserSetting.BillingPreference = "wallet_first"
	require.Nil(t, PreConsumeBilling(ctx, 20, info))
	assert.Equal(t, BillingSourceUSD, info.BillingSource)
	assertFunds(80, 20, 20)
	require.ErrorIs(t, PreConsumeBilling(ctx, 20, request("failed")), model.ErrUSDConflict)
	require.NoError(t, info.Billing.Reserve(40))
	var refused *types.NewAPIError
	require.ErrorAs(t, info.Billing.ReserveBeforeSubmit(101), &refused)
	assert.Equal(t, types.ErrorCodeInsufficientUserQuota, refused.GetErrorCode())
	require.NotNil(t, PreConsumeBilling(ctx, legacy+1, info))
	assert.Equal(t, 40, info.FinalPreConsumedQuota)
	assertFunds(60, 40, 40)
	info.Billing.Refund(ctx)
	info.Billing.Refund(ctx)
	assert.Error(t, info.Billing.Settle(30))
	assert.Error(t, info.Billing.Reserve(50))
	assertFunds(100, 0, 0)

	zero := request("zero")
	require.Nil(t, PreConsumeBilling(ctx, 0, zero))
	assert.True(t, zero.Billing.NeedsRefund())
	zero.Billing.Refund(ctx)
	assert.Error(t, zero.Billing.Settle(5))
	entries, err := model.ListUSDEntries(userID, "", 0, 1)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "refund", entries[0].Kind)
	assert.Equal(t, zero.RequestId, entries[0].Reference)
	assertFunds(100, 0, 0)

	for _, tc := range []struct {
		ref          string
		hold, actual int
		balance      int64
		used         int
	}{
		{"exact", 10, 10, 90, 10},
		{"extra", 0, 20, 70, 30},
		{"free", 0, 0, 70, 30},
	} {
		info := request(tc.ref)
		require.Nil(t, PreConsumeBilling(ctx, tc.hold, info))
		require.NoError(t, SettleBilling(ctx, info, tc.actual))
		require.NoError(t, info.Billing.Settle(tc.actual))
		info.Billing.Refund(ctx)
		assert.ErrorIs(t, model.RefundUSD(userID, tc.ref), model.ErrUSDConflict)
		assertFunds(tc.balance, 0, tc.used)
	}

	// The final successful group owns the price snapshot, not the amount
	// held. A missing rate, failed reserve or subsequent admin edit must
	// not reprice accepted work.
	info = request("retry")
	const expr = `tier("base", p * 2)`
	info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{
		BillingMode: "tiered_expr", ExprString: expr, ExprHash: billingexpr.ExprHashString(expr),
		EstimatedPromptTokens: 75, EstimatedQuotaBeforeGroup: 75, QuotaPerUnit: relaycommon.USDQuotaPerUnit,
	}
	selectGroup := func(group string) *types.NewAPIError {
		info.UsingGroup, info.USD.RateBPS = group, rates[group]
		info.PriceData.GroupRatioInfo.GroupRatio = float64(rates[group]) / 10000
		return PrepareTieredBillingForSelectedGroup(ctx, info)
	}
	require.Nil(t, selectGroup("initial"))
	assertFunds(10, 60, 90)
	require.NotNil(t, selectGroup("not-configured"))
	require.Nil(t, selectGroup("cheaper"))
	assert.Equal(t, 45, info.TieredBillingSnapshot.EstimatedQuotaAfterGroup)
	require.Nil(t, selectGroup("same-rate"))
	assert.Equal(t, 60, info.Billing.GetPreConsumedQuota())
	require.NoError(t, model.SetUSDRates(userID, 1, map[string]int{}, "p1"))
	assert.ErrorIs(t, PreConsumeBilling(ctx, 65, info), model.ErrUSDConflict)
	assert.Error(t, info.Billing.Settle(-1))
	assertFunds(10, 60, 90)
	ok, quota, result := TryTieredSettle(info, billingexpr.TokenParams{P: 50, Len: 50})
	require.True(t, ok)
	require.NotNil(t, result)
	assert.Equal(t, 30, quota)
	require.NoError(t, SettleBilling(ctx, info, quota))
	assertFunds(40, 0, 60)
	entries, err = model.ListUSDEntries(userID, "", 0, 1)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, model.USDQuote{TokenID: tokenID, Group: "same-rate", Model: "priced", Version: 1, RateBPS: 6000, PriceVersion: "p1"}, entries[0].USDQuote)
}

// A USD customer's requests count like anyone else's, but their charges are
// written in USD and stay out of the site-currency totals.
func TestUSDConsumeCountsRequestAndNamesUSD(t *testing.T) {
	truncate(t)
	const userID, tokenID, channelID = 721, 722, 723
	const legacy = 10_000_000
	require.NoError(t, model.DB.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}))
	t.Cleanup(func() {
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDEntry{}).Error)
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDAccount{}).Error)
	})
	general := operation_setting.GetGeneralSetting()
	oldDisplay, oldRate := general.QuotaDisplayType, operation_setting.USDExchangeRate
	t.Cleanup(func() { general.QuotaDisplayType, operation_setting.USDExchangeRate = oldDisplay, oldRate })
	general.QuotaDisplayType, operation_setting.USDExchangeRate = operation_setting.QuotaDisplayTypeCNY, 7.3
	seedUser(t, userID, legacy)
	seedToken(t, tokenID, userID, "usd-consume", legacy)
	seedChannel(t, channelID)

	// 1000 input tokens at $10 per 1M plus two $10/1000 searches, all at 50%.
	const charge = 2500 + 5000
	consume := func(ref string, usd *relaycommon.USDPricing) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
		info := &relaycommon.RelayInfo{
			UserId: userID, TokenId: tokenID, TokenKey: "usd-consume", RequestId: ref, StartTime: time.Now(),
			OriginModelName: "usd-consume-model", BillingModelName: "usd-consume-model", UsingGroup: "half", USD: usd,
			ChannelMeta:           &relaycommon.ChannelMeta{ChannelId: channelID},
			PriceData:             hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 0.5}},
			TieredBillingSnapshot: makeSnapshot(`tier("standard", p * 10)`, 0.5, 0, 0),
			ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
				BuiltInTools: map[string]*relaycommon.BuildInToolInfo{"web_search": {CallCount: 2}},
			},
		}
		require.Nil(t, PreConsumeBilling(ctx, charge, info))
		PostTextConsumeQuota(ctx, info, &dto.Usage{PromptTokens: 1000, TotalTokens: 1000}, nil)
	}
	assertTotals := func(requests int) {
		t.Helper()
		used, count := getUserUsageAccounting(t, userID)
		assert.Equal(t, requests, count)
		assert.EqualValues(t, charge, used, "only the first request was paid in site currency")
		assert.EqualValues(t, charge, getChannelUsedQuota(t, channelID))
	}

	consume("site", nil)
	assertTotals(1)
	assert.Contains(t, getLastLog(t).Content, "web_search called 2 times, cost ¥0.073000")

	rates := map[string]int{"half": 5000}
	require.NoError(t, model.PrepareUSDAccount(userID, 0, rates, "p1"))
	require.NoError(t, model.CreditUSD(userID, 100_000, "fund-consume"))
	require.NoError(t, model.ActivateUSDAccount(userID, 1, "p1"))
	consume("usd", &relaycommon.USDPricing{Version: 1, Rates: rates, RateBPS: 5000, PriceVersion: "p1"})
	assertTotals(2)
	log := getLastLog(t)
	assert.Zero(t, log.Quota)
	assert.Contains(t, log.Content, "web_search called 2 times, cost $0.010000")
	account, err := model.GetUSDAccount(userID)
	require.NoError(t, err)
	assert.EqualValues(t, 100_000-charge, account.Balance)
}

// A USD customer is told about money in USD, whatever currency the site shows:
// once when the wallet drops below the threshold, and when it or a key runs out.
func TestUSDLowBalanceIsReportedInUSD(t *testing.T) {
	truncate(t)
	const userID, tokenID = 725, 726
	const dollar = relaycommon.USDQuotaPerUnit
	require.NoError(t, model.DB.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}))
	general, fetch := operation_setting.GetGeneralSetting(), system_setting.GetFetchSetting()
	oldDisplay, oldFetch, oldRate := general.QuotaDisplayType, *fetch, operation_setting.USDExchangeRate
	oldRemind, oldLimit, oldRedis := common.QuotaRemindEnabled, constant.NotifyLimitCount, common.RedisEnabled
	oldClient, oldWorker := httpClient, system_setting.WorkerUrl
	t.Cleanup(func() {
		general.QuotaDisplayType, *fetch, operation_setting.USDExchangeRate = oldDisplay, oldFetch, oldRate
		common.QuotaRemindEnabled, constant.NotifyLimitCount, common.RedisEnabled = oldRemind, oldLimit, oldRedis
		httpClient, system_setting.WorkerUrl = oldClient, oldWorker
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDEntry{}).Error)
		assert.NoError(t, model.DB.Where("user_id = ?", userID).Delete(&model.USDAccount{}).Error)
	})
	general.QuotaDisplayType, operation_setting.USDExchangeRate = operation_setting.QuotaDisplayTypeCNY, 7.3
	common.QuotaRemindEnabled, constant.NotifyLimitCount, common.RedisEnabled = true, 100, false
	fetch.EnableSSRFProtection = false
	reminders := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reminders <- string(body)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""

	seedUser(t, userID, 10*dollar)
	seedToken(t, tokenID, userID, "usd-reminder", 50*dollar)
	rates := map[string]int{"default": 10000}
	require.NoError(t, model.PrepareUSDAccount(userID, 0, rates, "p1"))
	require.NoError(t, model.CreditUSD(userID, 20*dollar, "fund-reminder"))
	require.NoError(t, model.ActivateUSDAccount(userID, 1, "p1"))
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	start := func(ref string, hold int) (*relaycommon.RelayInfo, *types.NewAPIError) {
		info := &relaycommon.RelayInfo{
			UserId: userID, TokenId: tokenID, TokenKey: "usd-reminder", RequestId: ref, OriginModelName: "priced", UsingGroup: "default",
			UserSetting: dto.UserSetting{NotifyType: dto.NotifyTypeWebhook, WebhookUrl: server.URL, QuotaWarningThreshold: 12 * dollar},
			USD:         &relaycommon.USDPricing{Version: 1, Rates: rates, RateBPS: 10000, PriceVersion: "p1"},
		}
		return info, PreConsumeBilling(ctx, hold, info)
	}
	// Three requests at once. Their holds leave $5 to spend, but $16 remain
	// after the first charge; the second one takes the wallet from $16 to $11.
	var running []*relaycommon.RelayInfo
	for _, ref := range []string{"first", "second", "third"} {
		info, apiErr := start(ref, 5*dollar)
		require.Nil(t, apiErr)
		running = append(running, info)
	}
	for i, charge := range []int{4 * dollar, 5 * dollar, 2 * dollar} {
		require.NoError(t, SettleBilling(ctx, running[i], charge))
		require.NoError(t, SettleBilling(ctx, running[i], charge), "a repeated settlement is not another charge")
	}
	select {
	case reminder := <-reminders:
		assert.Contains(t, reminder, "$11.000000")
		assert.NotContains(t, reminder, "¥")
	case <-time.After(5 * time.Second):
		t.Fatal("no low-balance reminder")
	}
	select {
	case reminder := <-reminders:
		t.Fatalf("reminded twice: %s", reminder)
	case <-time.After(200 * time.Millisecond):
	}

	_, apiErr := start("too-expensive", 10*dollar)
	require.NotNil(t, apiErr)
	assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
	assert.Contains(t, apiErr.Error(), "$9.000000")
	_, apiErr = start("beyond-the-key", 40*dollar)
	require.NotNil(t, apiErr)
	assert.Equal(t, types.ErrorCodePreConsumeTokenQuotaFailed, apiErr.GetErrorCode())
	assert.Contains(t, apiErr.Error(), "need quota: $40.000000")
	assert.NotContains(t, apiErr.Error(), "¥")
}

// journalOutage fails journal transactions the way a database outage does: the
// commit is refused, or it goes through and only its confirmation is lost.
type journalOutage struct {
	*sql.DB
	refused, unconfirmed atomic.Int32
}

func (p *journalOutage) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &journalTx{Tx: tx, outage: p}, nil
}

type journalTx struct {
	*sql.Tx
	outage *journalOutage
	posted bool
}

func (t *journalTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	t.posted = t.posted || strings.HasPrefix(query, "INSERT INTO `usd_entries`")
	return t.Tx.ExecContext(ctx, query, args...)
}

func (t *journalTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	t.posted = t.posted || strings.HasPrefix(query, "INSERT INTO `usd_entries`")
	return t.Tx.QueryContext(ctx, query, args...)
}

func (t *journalTx) Commit() error {
	if t.posted && t.outage.refused.Add(-1) >= 0 {
		return errors.Join(errors.New("database is unavailable"), t.Tx.Rollback())
	}
	if t.posted && t.outage.unconfirmed.Add(-1) >= 0 {
		return errors.Join(errors.New("connection lost"), t.Tx.Commit())
	}
	return t.Tx.Commit()
}

// The customer already has the answer when the settlement is written. A failed
// write must neither give it away nor keep the hold frozen.
func TestUSDSettlementOutage(t *testing.T) {
	const userID, tokenID, legacy = 731, 732, 1000
	truncate(t)
	require.NoError(t, model.DB.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}))
	seedUser(t, userID, legacy)
	seedToken(t, tokenID, userID, "usd-outage", legacy)
	rates := map[string]int{"default": 10000}
	require.NoError(t, model.PrepareUSDAccount(userID, 0, rates, "p1"))
	require.NoError(t, model.CreditUSD(userID, 100, "outage-fund"))
	require.NoError(t, model.ActivateUSDAccount(userID, 1, "p1"))

	healthy := model.DB
	pool, err := healthy.DB()
	require.NoError(t, err)
	outage := &journalOutage{DB: pool}
	model.DB, err = gorm.Open(&sqlite.Dialector{Conn: outage}, &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		model.DB = healthy
		assert.NoError(t, healthy.Where("user_id = ?", userID).Delete(&model.USDEntry{}).Error)
		assert.NoError(t, healthy.Where("user_id = ?", userID).Delete(&model.USDAccount{}).Error)
	})
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	request := func(ref string) *relaycommon.RelayInfo {
		return &relaycommon.RelayInfo{
			UserId: userID, TokenId: tokenID, TokenKey: "usd-outage", RequestId: ref, OriginModelName: "priced", UsingGroup: "default",
			USD: &relaycommon.USDPricing{Version: 1, Rates: rates, RateBPS: 10000, PriceVersion: "p1"},
		}
	}
	// Every case must end with one terminal entry, no hold and equal charges on
	// the account and the token.
	ends := func(ref, kind string, balance int64) {
		t.Helper()
		require.Eventually(t, func() bool {
			var entries []model.USDEntry
			require.NoError(t, healthy.Where("user_id = ? AND reference = ?", userID, ref).Order("id").Find(&entries).Error)
			account, err := model.GetUSDAccount(userID)
			require.NoError(t, err)
			return len(entries) == 2 && entries[1].Kind == kind && account.Held == 0 && account.Balance == balance &&
				getTokenRemainQuota(t, tokenID) == legacy-100+int(balance)
		}, 5*time.Second, 20*time.Millisecond)
	}

	info := request("refused-charge")
	require.Nil(t, PreConsumeBilling(ctx, 10, info))
	outage.refused.Store(3)
	assert.Error(t, SettleBilling(ctx, info, 25))
	info.Billing.Refund(ctx)
	ends("refused-charge", "settle", 75)

	info = request("unconfirmed-charge")
	require.Nil(t, PreConsumeBilling(ctx, 20, info))
	outage.unconfirmed.Store(1)
	assert.Error(t, SettleBilling(ctx, info, 5))
	info.Billing.Refund(ctx)
	ends("unconfirmed-charge", "settle", 70)

	info = request("refused-refund")
	require.Nil(t, PreConsumeBilling(ctx, 30, info))
	outage.refused.Store(4)
	info.Billing.Refund(ctx)
	ends("refused-refund", "refund", 70)

	// The request is rejected although its hold was recorded.
	outage.unconfirmed.Store(1)
	info = request("unconfirmed-start")
	require.NotNil(t, PreConsumeBilling(ctx, 40, info))
	assert.Nil(t, info.Billing)
	ends("unconfirmed-start", "refund", 70)

	// The process died before it could settle. A usage log proves that the
	// answer was delivered; an unreadable one proves nothing either way.
	logCharge := func(ref, other string) {
		t.Helper()
		require.NoError(t, healthy.Create(&model.Log{UserId: userID, Type: model.LogTypeConsume, RequestId: ref, Other: other}).Error)
	}
	for _, ref := range []string{"dead-delivered", "dead-dearer", "dead-cut-off", "dead-unclear", "still-running"} {
		require.Nil(t, PreConsumeBilling(ctx, 10, request(ref)))
	}
	logCharge("dead-delivered", `{"usd_calculated_units":4}`)
	logCharge("dead-dearer", `{"usd_calculated_units":13}`)
	logCharge("dead-unclear", `{}`)
	require.NoError(t, healthy.Create(&model.Log{UserId: userID + 1, Type: model.LogTypeConsume, RequestId: "dead-cut-off", Other: `{"usd_calculated_units":9}`}).Error)
	now := common.GetTimestamp()
	require.NoError(t, healthy.Model(&model.USDEntry{}).Where("user_id = ? AND reference LIKE ?", userID, "dead-%").Update("created_at", now-100).Error)
	for range 2 {
		assert.ErrorContains(t, closeExpiredUSDHolds(now-200, now-50), "dead-unclear", "an operator has to find the request")
	}
	account, err := model.GetUSDAccount(userID)
	require.NoError(t, err)
	assert.Equal(t, int64(20), account.Held, "an unclear and a running request keep their holds")
	assert.Equal(t, int64(70-4-13-20), account.Balance)
	assert.Equal(t, legacy-30-4-13-20, getTokenRemainQuota(t, tokenID))
	require.NoError(t, healthy.Where("request_id = ?", "dead-unclear").Delete(&model.Log{}).Error)
	require.NoError(t, closeExpiredUSDHolds(now-200, now-50))
	require.NoError(t, model.RefundUSD(userID, "still-running"))
	require.NoError(t, model.IncreaseTokenQuota(tokenID, "usd-outage", 10))
	ends("dead-unclear", "refund", 53)
}

func TestUSDCatalogAndToolIsolation(t *testing.T) {
	for _, bad := range []string{
		`{}`,
		`{"currency":"CNY","version":"v1","models":{"mock":"p * 10"}}`,
		`{"currency":"USD","version":"v1","status":"pending","models":{"mock":"p * 10"}}`,
		`{"status":"approved","currency":"USD","version":"v1","models":{"mock":"p * 10","mock":"p * 1"}}`,
		`{"status":"approved","currency":"USD","version":"v1","models":{"*":"p * 8"}}`,
		`{"status":"approved","currency":"USD","version":"v1","models":{"absent":"builtin"}}`,
		`{"status":"approved","currency":"USD","version":"v1","models":{"mock":"bad expression"}}`,
		`{"status":"approved","currency":"USD","version":"v1","models":{"mock":"p * -1"}}`,
	} {
		_, err := parseUSDCatalog([]byte(bad))
		require.Error(t, err, bad)
	}
	data, err := os.ReadFile("../usd-billing.example.json")
	require.NoError(t, err)
	_, err = parseUSDCatalog(data)
	require.Error(t, err, "example must never become active merely by being mounted")
	data = bytes.Replace(data, []byte(`"status": "example"`), []byte(`"status": "approved"`), 1)
	book, err := parseUSDCatalog(data)
	require.NoError(t, err)
	require.NotEmpty(t, book.Models["deepseek-v4-pro"])
	require.NotEqual(t, "builtin", book.Models["deepseek-v4-pro"])
	for _, key := range []string{"search_std", "search_pro", "search_strategy_max"} {
		require.Positive(t, operation_setting.GetToolPriceForModel(key, "standard"))
		require.Zero(t, operation_setting.GetOfficialToolPriceForModel(key, "standard"), "never treat CNY as USD")
	}
	override := "web_search:usd-isolation*"
	operation_setting.SetToolPriceForTest(override, 70)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest(override) })
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
		BuiltInTools: map[string]*relaycommon.BuildInToolInfo{"web_search": {CallCount: 2}},
	}}
	get := func() int64 {
		summary := textQuotaSummary{ModelName: "usd-isolation-test", GroupRatio: 0.25}
		return calculateTextToolCallSurcharge(ctx, info, &summary).IntPart()
	}
	oldCost := get()
	require.EqualValues(t, 17500, oldCost)
	info.USD = &relaycommon.USDPricing{}
	require.EqualValues(t, 2500, get()) // $10/1000 calls x 2 x 25%, never the converted retail rate.
	info.USD = nil
	require.Equal(t, oldCost, get())
}

// A review file is input to offline arithmetic checks only. Passing these
// cases does not attest that a provider still publishes these list prices.
func TestUSDCandidatePriceBoundaries(t *testing.T) {
	data, err := os.ReadFile("testdata/usd-pending.json")
	require.NoError(t, err)
	_, err = parseUSDCatalog(data)
	require.Error(t, err, "pending prices must not be used when mounted")
	before := activeUSD.Load()
	require.Error(t, InitUSDBilling("testdata/usd-pending.json"))
	require.Same(t, before, activeUSD.Load())
	copyForTest := bytes.Replace(data, []byte(`"status": "pending"`), []byte(`"status": "approved"`), 1)
	book, err := parseUSDCatalog(copyForTest)
	require.NoError(t, err)
	require.Len(t, book.Models, 18)
	for _, tc := range []struct {
		name   string
		model  string
		tokens billingexpr.TokenParams
		ratio  float64
		list   float64
		debit  int
	}{
		{"claude-mixed-ttl", "claude-haiku-4-5-20251001", billingexpr.TokenParams{P: 100000, C: 20000, CR: 50000, CC: 10000, CC1h: 10000, Len: 170000}, 0.2, 0.2375, 23750},
		{"gpt-cached", "gpt-4o", billingexpr.TokenParams{P: 100000, C: 100000, CR: 50000, Len: 150000}, 0.5, 1.3125, 328125},
		{"gemini-standard", "gemini-2.5-pro", billingexpr.TokenParams{P: 190000, C: 20000, CR: 10000, Len: 200000}, 0.2, 0.43875, 43875},
		{"gemini-long", "gemini-2.5-pro", billingexpr.TokenParams{P: 190001, C: 20000, CR: 10000, Len: 200001}, 0.2, 0.7775025, 77750},
		{"gemini-audio-round-half", "gemini-2.5-flash", billingexpr.TokenParams{P: 50000, AI: 20000, C: 8000, CR: 10000, Len: 80000}, 0.25, 0.0553, 6913},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expr := book.Models[tc.model]
			require.NotEmpty(t, expr)
			snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expr, ExprHash: billingexpr.ExprHashString(expr), GroupRatio: tc.ratio, QuotaPerUnit: relaycommon.USDQuotaPerUnit, ExprVersion: billingexpr.ExprVersion(expr)}
			got, err := billingexpr.ComputeTieredQuota(snapshot, tc.tokens)
			require.NoError(t, err)
			require.InDelta(t, tc.list, got.ActualQuotaBeforeGroup/relaycommon.USDQuotaPerUnit, 1e-12)
			require.Equal(t, tc.debit, got.ActualQuotaAfterGroup)
		})
	}
}

// Prices are USD per million tokens. Exercise individual dimensions rather
// than only the sum: swapping a cache read and write must fail this test.
func TestUSDStandardCatalog(t *testing.T) {
	data, err := os.ReadFile("../usd-billing.standard.json")
	require.NoError(t, err)
	book, err := parseUSDCatalog(data)
	require.NoError(t, err)
	type prices struct{ input, output, read, shortWrite, longWrite float64 }
	models := map[string]prices{
		"claude-fable-5-2":          {8, 40, .20, 10, 16},
		"claude-fable-5-1":          {10, 50, .25, 12.5, 20},
		"claude-fable-5":            {10, 50, 1, 12.5, 20},
		"claude-opus-5-6":           {4, 20, .20, 5, 8},
		"claude-opus-5-5":           {4, 20, .20, 5, 8},
		"claude-opus-5":             {5, 25, .5, 6.25, 10},
		"claude-opus-4-8":           {5, 25, .5, 6.25, 10},
		"claude-opus-4-7":           {5, 25, .5, 6.25, 10},
		"claude-opus-4-6":           {5, 25, .5, 6.25, 10},
		"claude-sonnet-5-6":         {2, 10, .1, 2.5, 4},
		"claude-sonnet-5-5":         {2, 10, .1, 2.5, 4},
		"claude-sonnet-5":           {2, 10, .2, 2.5, 4},
		"claude-sonnet-4-6":         {3, 15, .3, 3.75, 6},
		"claude-haiku-4-5-20251001": {1, 5, .10, 1.25, 2},
		"claude-haiku-5-5":          {.1, .5, .01, .125, .2},
		"gpt-6.3-astra":             {8, 40, .40, 10, 20},
		"gpt-6.2-astra":             {8, 40, .40, 10, 20},
		"gpt-6.2-sol":               {2, 10, .10, 2.5, 5},
		"gpt-6.1-sol":               {2, 10, .10, 2.5, 5},
		"gpt-6.1-terra":             {1, 5, .05, 1.25, 2.5},
		"gpt-6-sol":                 {2, 10, .20, 2.5, 5},
		"gpt-5.6-sol":               {5, 30, .50, 6.25, 12.5},
		"gpt-6-luna":                {.10, .50, .01, .125, .25},
		"gpt-6-astra":               {10, 50, 1, 12.5, 25},
		"gemini-4-carbon":           {4, 20, .2, 0, 0},
		"gemini-4-neon":             {3, 15, .15, 0, 0},
		"gemini-4-hydrogen":         {1.5, 7.5, .075, 0, 0},
		"gemini-3.5-flash-lite":     {.3, 2.5, .03, 0, 0},
		"gemini-3.1-pro-preview":    {2, 12, .2, 0, 0},
	}
	require.Len(t, book.Models, len(models))
	for name, base := range models {
		t.Run(name, func(t *testing.T) {
			expr := book.Models[name]
			require.NotEmpty(t, expr)
			isGPT := strings.HasPrefix(name, "gpt-")
			check := func(length float64, want prices) {
				t.Helper()
				probes := []billingexpr.TokenParams{{P: 1}, {C: 1}, {CR: 1}, {CC: 1}, {CC1h: 1}}
				if isGPT {
					probes[4] = billingexpr.TokenParams{CC12h: 1}
				}
				for k, expected := range []float64{want.input, want.output, want.read, want.shortWrite, want.longWrite} {
					params := probes[k]
					params.Len = length
					val, _, e := billingexpr.RunExpr(expr, params)
					require.NoError(t, e)
					require.InDelta(t, expected, val, 1e-10, "context=%v, component=%d", length, k)
				}
			}
			switch {
			case isGPT:
				check(272000, base)
				check(272001, prices{base.input * 2, base.output * 1.5, base.read * 2, base.shortWrite * 2, base.longWrite * 2})
			case name == "claude-haiku-5-5":
				check(100000, base)
				check(100001, prices{.5, 2.5, .05, .625, 1})
			case name == "gemini-3.1-pro-preview":
				check(200000, base)
				check(200001, prices{4, 18, .4, 0, 0})
			default:
				check(10000, base)
			}
		})
	}
	for _, old := range []string{"gemini-2.5-flash", "gemini-2.5-pro", "gpt-5-mini", "claude-sonnet-4-5-20250929", "unknown"} {
		require.NotContains(t, book.Models, old)
	}
	cutoff := time.Date(2027, time.January, 12, 0, 0, 0, 0, time.UTC).Unix()
	active := book.currentModels(cutoff - 1)
	after := book.currentModels(cutoff)
	require.Len(t, active, len(models))
	require.Len(t, after, len(models)-3)
	require.NotContains(t, after, "gemini-4-carbon")
	require.Contains(t, active, "gemini-4-carbon")
	require.Contains(t, after, "claude-opus-4-8")
}

// An otherwise healthy standby can have started before the first account was
// created. Neither its startup count nor any browser/token cache is authoritative.
func TestUSDRollbackGuard(t *testing.T) {
	truncate(t)
	require.NoError(t, model.DB.AutoMigrate(&model.USDAccount{}, &model.USDDraft{}, &model.USDEntry{}))
	initial := activeUSD.Load()
	t.Cleanup(func() {
		activeUSD.Store(initial)
		require.NoError(t, model.DB.Where("user_id = ?", 719).Delete(&model.USDEntry{}).Error)
		require.NoError(t, model.DB.Where("user_id = ?", 719).Delete(&model.USDAccount{}).Error)
	})
	seedUser(t, 719, 77777)
	seedToken(t, 721, 719, "drilllocal", 80000)
	require.NoError(t, InitUSDBilling(""))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	c.Set("token_id", 721)
	c.Set("token_key", "drilllocal")
	require.NoError(t, CheckUSDRoute(c, 719))
	require.NoError(t, model.PrepareUSDAccount(719, 0, map[string]int{"default": 2500}, "p1"))
	require.NoError(t, model.CreditUSD(719, 100, "fixture-credit"))
	require.NoError(t, CheckUSDRoute(c, 719), "a prepared customer still uses the original wallet")
	inFlight := &relaycommon.RelayInfo{UserId: 719, TokenId: 721, TokenKey: "drilllocal", UsingGroup: "default", OriginModelName: "mock", RequestId: "in-flight"}
	c.Set("token_quota", 80000)
	require.Nil(t, PreConsumeBilling(c, 500, inFlight))
	require.Equal(t, 77277, getUserQuota(t, 719))
	require.NoError(t, model.ActivateUSDAccount(719, 1, "p1"))
	// A request that started before the switch ends in the wallet it started in.
	require.NoError(t, SettleBilling(c, inFlight, 700))
	require.Equal(t, 77077, getUserQuota(t, 719))
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	c.Set("token_id", 721)
	c.Set("token_key", "drilllocal")
	assert.Error(t, CheckUSDRoute(c, 719), "worker that booted empty must reject newly enrolled accounts")
	info := &relaycommon.RelayInfo{UserId: 719, TokenId: 721, TokenKey: "drilllocal", UsingGroup: "default", OriginModelName: "mock", RequestId: "missing-proof"}
	assert.Error(t, PrepareUSDProfile(c, info))
	session, e := NewBillingSession(c, info, 0)
	assert.Nil(t, session)
	assert.NotNil(t, e)
	require.NoError(t, model.DB.Model(&model.Token{}).Where("id = ?", 721).Update("status", common.TokenStatusDisabled).Error)
	info.USD = &relaycommon.USDPricing{RateBPS: 2500, Rates: map[string]int{"default": 2500}, PriceVersion: "p1", Version: 1}
	assert.NotNil(t, PreConsumeBilling(c, 0, info), "cached active key must fail even when estimated debit is zero")
	a, err := model.GetUSDAccount(719)
	require.NoError(t, err)
	assert.EqualValues(t, 100, a.Balance)
	assert.Equal(t, 77077, getUserQuota(t, 719))
	require.NoError(t, model.DB.Model(&model.Token{}).Where("id = ?", 721).Update("status", common.TokenStatusEnabled).Error)
	// An inflight pre-consume with zero amount must prevent rollback.
	q := model.USDQuote{Group: "default", Model: "mock", TokenID: 721, RateBPS: 2500, Version: 1, PriceVersion: "p1"}
	stale := q
	stale.PriceVersion = "p2"
	require.ErrorIs(t, model.StartUSD(719, "bad-price", 0, stale), model.ErrUSDConflict)
	require.NoError(t, model.StartUSD(719, "pending", 0, q))
	require.NoError(t, model.SetUSDRates(719, 1, map[string]int{}, "p1"))
	require.ErrorIs(t, model.PrepareUSDRollback(719), model.ErrUSDConflict)
	require.NoError(t, model.RefundUSD(719, "pending"))
	require.NoError(t, model.PrepareUSDRollback(719))
	// A status-only mutation with an old object must not restore spent quota.
	tok, err := model.GetTokenByIds(721, 719)
	require.NoError(t, err)
	ok, err := model.TryReserveTokenQuota(721, tok.Key, 20, false)
	require.NoError(t, err)
	require.True(t, ok)
	tok.Status = common.TokenStatusDisabled
	require.NoError(t, tok.UpdateStatusOnly())
	require.Equal(t, 79280, getTokenRemainQuota(t, 721))
	require.Equal(t, 720, getTokenUsedQuota(t, 721))
}
