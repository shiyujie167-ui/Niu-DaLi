package model

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func settleUSD(userID int, ref string, actual int64, quote USDQuote, listUSD string) error {
	_, err := SettleUSD(userID, ref, actual, quote, listUSD)
	return err
}

func TestUSDWallet(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			versionQuery := "SELECT version()"
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "wallet.db") + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_txlock=immediate")
				versionQuery = "SELECT sqlite_version()"
			case "mysql":
				if os.Getenv("TEST_MYSQL_DSN") == "" {
					t.Skip("TEST_MYSQL_DSN not configured")
				}
				driver = mysql.Open(os.Getenv("TEST_MYSQL_DSN"))
			case "postgres":
				if os.Getenv("TEST_POSTGRES_DSN") == "" {
					t.Skip("TEST_POSTGRES_DSN not configured")
				}
				driver = postgres.Open(os.Getenv("TEST_POSTGRES_DSN"))
			}
			prefix := "wallet_test_" + strings.ToLower(common.GetRandomString(8)) + "_"
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: prefix}})
			require.NoError(t, err)
			pool, err := db.DB()
			require.NoError(t, err)
			oldDB, oldType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				DB = oldDB
				common.SetMainDatabaseType(oldType)
				assert.NoError(t, db.Migrator().DropTable(&USDEntry{}, &USDDraft{}, &USDAccount{}, &User{}))
				assert.NoError(t, pool.Close())
			})
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Log("database version:", version)
			require.NoError(t, db.AutoMigrate(&User{}))
			user := createReserveTestUser(t, 700)
			other := createReserveTestUser(t, 800)
			require.NoError(t, db.AutoMigrate(&USDAccount{}, &USDDraft{}, &USDEntry{}))
			exerciseUSDDraft(t, createReserveTestUser(t, 600).Id)
			exerciseUSDWallet(t, user.Id, other.Id)
			assert.Equal(t, 700, getUserQuotaFromDB(t, user.Id))
			assert.Equal(t, 800, getUserQuotaFromDB(t, other.Id))
		})
	}
}

func exerciseUSDWallet(t *testing.T, id, other int) {
	t.Helper()
	account, err := GetUSDAccount(id)
	require.NoError(t, err)
	assert.Nil(t, account)

	rates := map[string]int{"staff": 8000, "standard": 10000}
	quote := USDQuote{Group: "staff", Model: "fixture", Version: 1, PriceVersion: "price-1", RateBPS: 8000}
	for _, invalid := range []map[string]int{nil, {"": 1}, {"auto": 1}, {" staff": 1}, {"staff": 0}, {"staff": 10001}} {
		assert.ErrorIs(t, PrepareUSDAccount(id, 0, invalid, "price-1"), ErrUSDInvalid)
	}
	assert.ErrorIs(t, CreditUSD(id, 1, "before enrollment"), ErrUSDConflict)
	assert.ErrorIs(t, PrepareUSDAccount(other+100, 0, rates, "price-1"), ErrUSDInvalid)
	require.NoError(t, PrepareUSDAccount(id, 0, rates, "price-1"))
	require.NoError(t, PrepareUSDAccount(other, 0, rates, "price-1"))
	assert.Error(t, CreditUSD(id, -1, "negative"))
	assert.Error(t, CreditUSD(id, common.MaxWalletQuota+1, "oversize"))
	require.NoError(t, CreditUSD(id, 100, "receipt"))
	require.NoError(t, ActivateUSDAccount(id, 1, "price-1"))
	assert.ErrorIs(t, SetUSDRates(id, 0, rates, "price-1"), ErrUSDConflict)
	assert.ErrorIs(t, SetUSDRates(id, 2, rates, "price-1"), ErrUSDConflict)
	require.NoError(t, DB.AutoMigrate(&USDAccount{}, &USDDraft{}, &USDEntry{}))
	require.NoError(t, CreditUSD(id, 100, "receipt"))
	assert.ErrorIs(t, CreditUSD(id, 101, "receipt"), ErrUSDConflict)
	assert.ErrorIs(t, CreditUSD(other, 100, "receipt"), ErrUSDConflict)
	assert.Error(t, ReserveUSD(id, "task", -1, quote))
	assert.Error(t, ReserveUSD(id, "task", common.MaxQuota+1, quote))
	assert.Error(t, RefundUSD(id, "task"))
	bad := quote
	bad.RateBPS--
	assert.Error(t, ReserveUSD(id, "task", 10, bad))
	require.NoError(t, StartUSD(id, "task", 30, quote))
	assert.ErrorIs(t, StartUSD(id, "task", 30, quote), ErrUSDConflict)
	require.NoError(t, ReserveUSD(id, "task", 30, quote))
	assert.ErrorIs(t, ReserveUSD(id, "task", 101, quote), ErrUSDInsufficient)
	require.NoError(t, ReserveUSD(id, "task", 70, quote))
	final := quote
	final.Group, final.RateBPS = "standard", 10000
	require.NoError(t, ReserveUSD(id, "task", 40, final))
	require.NoError(t, SetUSDRates(id, 1, map[string]int{}, "price-1"))
	assert.ErrorIs(t, ReserveUSD(id, "new", 0, quote), ErrUSDConflict)
	assert.Error(t, settleUSD(id, "task", -1, final, ""))
	assert.ErrorIs(t, settleUSD(id, "task", 60, quote, ""), ErrUSDConflict)
	require.NoError(t, settleUSD(id, "task", 60, final, ""))
	require.NoError(t, settleUSD(id, "task", 60, final, ""))
	assert.ErrorIs(t, settleUSD(id, "task", 65, final, ""), ErrUSDConflict)
	assert.ErrorIs(t, RefundUSD(id, "task"), ErrUSDConflict)
	entries, err := ListUSDEntries(id, "", 0, 20)
	require.NoError(t, err)
	require.Len(t, entries, 5)
	assert.Equal(t, final, entries[0].USDQuote)
	page, err := ListUSDEntries(id, "", 2, 2)
	require.NoError(t, err)
	assert.Equal(t, entries[2:4], page)
	for i, want := range []struct {
		kind                   string
		amount, delta, balance int64
	}{
		{"settle", 60, 10, 40}, {"reserve", 70, 0, 30}, {"reserve", 70, -40, 30},
		{"reserve", 30, -30, 70}, {"credit", 100, 100, 100},
	} {
		got := entries[i]
		assert.Equal(t, want.kind, got.Kind)
		assert.Equal(t, want.amount, got.Amount)
		assert.Equal(t, want.delta, got.Delta)
		assert.Equal(t, want.balance, got.Balance)
	}
	account, err = GetUSDAccount(id)
	require.NoError(t, err)
	require.NotNil(t, account)
	assert.Equal(t, map[string]int{}, account.Rates)
	assert.Equal(t, 2, account.Version)

	require.NoError(t, SetUSDRates(id, 2, rates, "price-1"))
	quote.Version = 3
	var wg sync.WaitGroup
	var attempts [2]error
	refs := []string{"first", "second"}
	for i, ref := range refs {
		wg.Go(func() { attempts[i] = StartUSD(id, ref, 35, quote) })
	}
	wg.Wait()
	winner := 0
	if attempts[0] != nil {
		winner = 1
	}
	require.NoError(t, attempts[winner])
	assert.ErrorIs(t, attempts[1-winner], ErrUSDInsufficient)
	require.NoError(t, RefundUSD(id, refs[winner]))
	require.NoError(t, StartUSD(id, "overdraft", 0, quote))
	require.NoError(t, settleUSD(id, "overdraft", 55, quote, ""))
	assert.ErrorIs(t, StartUSD(id, "blocked", 0, quote), ErrUSDInsufficient)
	account, err = GetUSDAccount(id)
	require.NoError(t, err)
	assert.Equal(t, int64(-15), account.Balance)
	credits, spent, err := USDAccountTotals(id)
	require.NoError(t, err)
	assert.Equal(t, int64(100), credits)
	assert.Equal(t, int64(115), spent)

	// Only a hold without a terminal entry expires, counted from its last
	// authorization, and exactly one of several nodes closes it.
	require.NoError(t, CreditUSD(id, 100, "expiry"))
	for _, ref := range []string{"expired-charge", "expired-refund", "renewed", "recent"} {
		require.NoError(t, StartUSD(id, ref, 10, quote))
	}
	// Open holds lower the balance but are not spent; a customer who is only
	// prepared for USD has no wallet to show.
	wallets, err := USDWallets([]int{id, other, other + 100})
	require.NoError(t, err)
	assert.Equal(t, map[int]USDWallet{id: {UserID: id, Balance: -15 + 100 - 40, Spent: 115}}, wallets)
	require.NoError(t, DB.Model(&USDEntry{}).Where("user_id = ? AND reference <> ?", id, "recent").Update("created_at", 1000).Error)
	require.NoError(t, ReserveUSD(id, "renewed", 20, quote))
	holds, err := ExpiredUSDHolds(1000, 1001)
	require.NoError(t, err)
	require.Len(t, holds, 2)
	assert.Equal(t, []string{"expired-charge", "expired-refund"}, []string{holds[0].Reference, holds[1].Reference})
	for _, window := range [][2]int64{{999, 1000}, {1001, 1002}} {
		none, err := ExpiredUSDHolds(window[0], window[1])
		require.NoError(t, err)
		assert.Empty(t, none)
	}
	for i, hold := range holds {
		var closed [2]bool
		var closeErrs [2]error
		for n := range closed {
			wg.Go(func() { closed[n], closeErrs[n] = CloseUSDHold(hold, 7, i == 0) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(closeErrs[:]...))
		assert.NotEqual(t, closed[0], closed[1])
	}
	require.NoError(t, RefundUSD(id, "renewed"))
	require.NoError(t, RefundUSD(id, "recent"))
	account, err = GetUSDAccount(id)
	require.NoError(t, err)
	assert.Equal(t, int64(-15+100-7), account.Balance)
	assert.Zero(t, account.Held)

	quote.Version = 1
	require.NoError(t, CreditUSD(other, common.MaxWalletQuota, "max"))
	require.NoError(t, ActivateUSDAccount(other, 1, "price-1"))
	require.NoError(t, StartUSD(other, "refund", 50, quote))
	assert.Error(t, CreditUSD(other, 1, "would prevent refund"))
	require.NoError(t, RefundUSD(other, "refund"))
	require.NoError(t, RefundUSD(other, "refund"))
	assert.ErrorIs(t, settleUSD(other, "refund", 50, quote, ""), ErrUSDConflict)
	assert.ErrorIs(t, ReserveUSD(other, "refund", 50, quote), ErrUSDConflict)
	require.NoError(t, StartUSD(other, "race", 50, quote))
	credits, spent, err = USDAccountTotals(other)
	require.NoError(t, err)
	assert.Equal(t, int64(common.MaxWalletQuota), credits)
	assert.Zero(t, spent)
	var settleErr, refundErr error
	wg.Go(func() { settleErr = settleUSD(other, "race", 40, quote, "") })
	wg.Go(func() { refundErr = RefundUSD(other, "race") })
	wg.Wait()
	account, err = GetUSDAccount(other)
	require.NoError(t, err)
	if settleErr == nil {
		assert.ErrorIs(t, refundErr, ErrUSDConflict)
		assert.Equal(t, int64(common.MaxWalletQuota-40), account.Balance)
	} else {
		assert.ErrorIs(t, settleErr, ErrUSDConflict)
		assert.NoError(t, refundErr)
		assert.Equal(t, int64(common.MaxWalletQuota), account.Balance)
	}
}

// A prepared customer must stay invisible to everything that asks whether the
// USD account is in use, and no credit may get lost around the switch.
func exerciseUSDDraft(t *testing.T, id int) {
	t.Helper()
	quote := USDQuote{Group: "staff", Model: "fixture", Version: 2, PriceVersion: "price-2", RateBPS: 2500}
	require.NoError(t, PrepareUSDAccount(id, 0, map[string]int{"staff": 5000}, "price-1"))
	assert.ErrorIs(t, PrepareUSDAccount(id, 0, map[string]int{"staff": 2500}, "price-1"), ErrUSDConflict)
	assert.ErrorIs(t, ActivateUSDAccount(id, 1, "price-1"), ErrUSDInsufficient)
	require.NoError(t, CreditUSD(id, 100, "draft-1"))
	require.NoError(t, CreditUSD(id, 100, "draft-1"))
	assert.ErrorIs(t, CreditUSD(id, 101, "draft-1"), ErrUSDConflict)
	require.NoError(t, PrepareUSDAccount(id, 1, map[string]int{"staff": 2500}, "price-2"))
	assert.ErrorIs(t, PrepareUSDAccount(id, 1, map[string]int{"staff": 1}, "price-2"), ErrUSDConflict)
	draft, err := GetUSDDraft(id)
	require.NoError(t, err)
	require.NotNil(t, draft)
	assert.Equal(t, USDAccount{UserID: id, Balance: 100, Version: 2, PriceVersion: "price-2", Rates: map[string]int{"staff": 2500}}, draft.USDAccount)
	account, err := GetUSDAccount(id)
	require.NoError(t, err)
	assert.Nil(t, account)
	assert.ErrorIs(t, StartUSD(id, "too-early", 0, quote), ErrUSDConflict)
	assert.ErrorIs(t, SetUSDRates(id, 2, map[string]int{"staff": 1}, "price-2"), ErrUSDConflict)
	assert.ErrorIs(t, ActivateUSDAccount(id, 1, "price-2"), ErrUSDConflict)
	assert.ErrorIs(t, ActivateUSDAccount(id, 2, "price-1"), ErrUSDConflict)

	var wg sync.WaitGroup
	var credits, switches [2]error
	for i, receipt := range []string{"draft-2", "draft-3"} {
		wg.Go(func() { credits[i] = CreditUSD(id, 10, receipt) })
		wg.Go(func() { switches[i] = ActivateUSDAccount(id, 2, "price-2") })
	}
	wg.Wait()
	for _, err := range credits {
		require.NoError(t, err)
	}
	if switches[0] != nil {
		switches[0], switches[1] = switches[1], switches[0]
	}
	require.NoError(t, switches[0])
	assert.ErrorIs(t, switches[1], ErrUSDConflict)
	draft, err = GetUSDDraft(id)
	require.NoError(t, err)
	assert.Nil(t, draft)
	account, err = GetUSDAccount(id)
	require.NoError(t, err)
	require.NotNil(t, account)
	assert.Equal(t, USDAccount{UserID: id, Balance: 120, Version: 2, PriceVersion: "price-2", Rates: map[string]int{"staff": 2500}}, *account)
	total, spent, err := USDAccountTotals(id)
	require.NoError(t, err)
	assert.Equal(t, int64(120), total)
	assert.Zero(t, spent)
	require.NoError(t, CreditUSD(id, 100, "draft-1"))
	assert.ErrorIs(t, PrepareUSDAccount(id, 0, map[string]int{"staff": 1}, "price-2"), ErrUSDConflict)
	require.NoError(t, StartUSD(id, "live", 20, quote))
	require.NoError(t, settleUSD(id, "live", 15, quote, ""))

	// Someone enrolled on a release that ignores drafts and paid in there. The
	// account in use wins; a leftover draft must neither take money nor replace it.
	require.NoError(t, DB.Create(&USDDraft{USDAccount{UserID: id, Balance: 7, Version: 1, PriceVersion: "price-2", Rates: map[string]int{"staff": 1}}}).Error)
	require.NoError(t, CreditUSD(id, 1, "after-rollback"))
	assert.ErrorIs(t, ActivateUSDAccount(id, 1, "price-2"), ErrUSDConflict)
	account, err = GetUSDAccount(id)
	require.NoError(t, err)
	assert.Equal(t, int64(106), account.Balance)
}
