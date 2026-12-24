package model

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const repriceUser, repriceHour = 3, int64(1_700_002_800)

// repriceState is everything a reprice may change.
type repriceState struct {
	Balance  int64
	Charges  map[string]string
	Logs     map[string]string
	Usage    map[string]int64
	Channels map[int]int64
	Budgets  map[int]string
}

func readRepriceState(t *testing.T) repriceState {
	t.Helper()
	state := repriceState{Charges: map[string]string{}, Logs: map[string]string{}, Usage: map[string]int64{}, Channels: map[int]int64{}, Budgets: map[int]string{}}
	account, err := GetUSDAccount(repriceUser)
	require.NoError(t, err)
	state.Balance = account.Balance
	var entries []USDEntry
	require.NoError(t, DB.Where("kind = ?", "settle").Find(&entries).Error)
	for _, entry := range entries {
		state.Charges[entry.Reference] = fmt.Sprintf("%d at %d", entry.Amount, entry.RateBPS)
	}
	var logs []Log
	require.NoError(t, LOG_DB.Find(&logs).Error)
	for _, log := range logs {
		state.Logs[log.RequestId] = log.Content + " " + log.Other
	}
	var usage []USDUsage
	require.NoError(t, DB.Find(&usage).Error)
	for _, row := range usage {
		state.Usage[fmt.Sprintf("%d %s %s %d", row.CreatedAt-repriceHour, row.ModelName, row.UseGroup, row.ChannelID)] += row.USDUnits
	}
	var channels []Channel
	require.NoError(t, DB.Find(&channels).Error)
	for _, channel := range channels {
		state.Channels[channel.Id] = channel.UsedUSDUnits
	}
	var tokens []Token
	require.NoError(t, DB.Find(&tokens).Error)
	for _, token := range tokens {
		state.Budgets[token.Id] = fmt.Sprintf("%d left, %d used", token.RemainQuota, token.UsedQuota)
	}
	return state
}

func assertUSDBooksBalance(t *testing.T) {
	t.Helper()
	account, err := GetUSDAccount(repriceUser)
	require.NoError(t, err)
	credits, spent, err := USDAccountTotals(repriceUser)
	require.NoError(t, err)
	assert.Equal(t, account.Balance+account.Held, credits-spent, "credits minus charges")
	var moved int64
	require.NoError(t, DB.Model(&USDEntry{}).Where("user_id = ?", repriceUser).Select("SUM(delta)").Scan(&moved).Error)
	assert.Equal(t, account.Balance, moved, "every change of the balance has an entry")
	var last USDEntry
	require.NoError(t, DB.Where("user_id = ?", repriceUser).Order("id DESC").First(&last).Error)
	assert.Equal(t, account.Balance, last.Balance)
	logged, err := sumLoggedUSD(LOG_DB.Table("logs"), []int{repriceUser})
	require.NoError(t, err)
	assert.Equal(t, spent, logged, "the logs show what was charged")
	var collected, channels int64
	require.NoError(t, DB.Model(&USDUsage{}).Select("SUM(usd_units)").Scan(&collected).Error)
	require.NoError(t, DB.Model(&Channel{}).Select("SUM(used_usd_units)").Scan(&channels).Error)
	assert.Equal(t, spent, collected)
	assert.Equal(t, spent, channels)
}

func finishUSDReprice(t *testing.T, id int) {
	t.Helper()
	var wait sync.WaitGroup
	failures := make([]error, 4)
	for i := range failures {
		wait.Go(func() {
			for finished := false; !finished && failures[i] == nil; {
				finished, failures[i] = ContinueUSDReprice(id)
			}
		})
	}
	wait.Wait()
	for _, failure := range failures {
		require.NoError(t, failure)
	}
}

func useRepriceTestDB(t *testing.T, dialect string, db, logDB *gorm.DB) {
	t.Helper()
	previousDB, previousLogDB, previousRedis := DB, LOG_DB, common.RedisEnabled
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	DB, LOG_DB, common.RedisEnabled = db, logDB, false
	common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
	initCol()
	t.Cleanup(func() {
		DB, LOG_DB, common.RedisEnabled = previousDB, previousLogDB, previousRedis
		common.SetDatabaseTypes(previousType, previousLogType)
		initCol()
	})
	for range 2 {
		require.NoError(t, db.AutoMigrate(&User{}, &Channel{}, &Token{}, &USDAccount{}, &USDDraft{}, &USDEntry{}, &USDUsage{}, &USDUsageCursor{}, &USDReprice{}, &USDRepriceItem{}))
		require.NoError(t, logDB.AutoMigrate(&Log{}))
	}
	require.NoError(t, db.Create(&User{Id: repriceUser, Username: "dollar", AffCode: "dollar", Status: common.UserStatusEnabled}).Error)
	require.NoError(t, db.Create(&[]Channel{{Id: 1, Name: "east", Key: "sk-east"}, {Id: 2, Name: "west", Key: "sk-west"}}).Error)
	require.NoError(t, db.Create(&[]Token{
		{Id: 11, UserId: repriceUser, Key: "sk-one", Name: "one", RemainQuota: 9_000_000, Status: common.TokenStatusEnabled, ExpiredTime: -1},
		{Id: 12, UserId: repriceUser, Key: "sk-two", Name: "two", RemainQuota: 9_000_000, Status: common.TokenStatusEnabled, ExpiredTime: -1},
	}).Error)
	require.NoError(t, db.Create(&USDAccount{UserID: repriceUser, Rates: map[string]int{"vip": 2512, "base": 400, "gone": 5000}, Version: 1, PriceVersion: "book"}).Error)
	require.NoError(t, CreditUSD(repriceUser, 50_000_000, "receipt-1"))
}

type repriceCharge struct {
	ref, group, model, list string
	token, channel, rate    int
	version                 int
	units                   int64
	at                      int64
	content, extra          string
}

// post records a request the way the gateway does, and its log.
func (r repriceCharge) post(t *testing.T) {
	t.Helper()
	quote := USDQuote{TokenID: r.token, Group: r.group, Model: r.model, RateBPS: r.rate, Version: r.version, PriceVersion: "book"}
	require.NoError(t, StartUSD(repriceUser, r.ref, r.units+100, quote))
	_, err := SettleUSD(repriceUser, r.ref, r.units, quote, r.list)
	require.NoError(t, err)
	require.NoError(t, DB.Model(&USDEntry{}).Where("reference = ?", r.ref).Update("created_at", r.at).Error)
	other := fmt.Sprintf(`{"billing_currency":"USD","group_ratio":%[1]v,"usd_calculated_units":%[2]d,"usd_rate_bps":%[3]d,"user_group_ratio":%[1]v%[4]s,"admin_info":{"use_channel":["%[5]d"]}}`,
		float64(r.rate)/10000, r.units, r.rate, r.extra, r.channel)
	require.NoError(t, LOG_DB.Create(&Log{UserId: repriceUser, Username: "dollar", TokenId: r.token, Group: r.group, ModelName: r.model, ChannelId: r.channel,
		Type: LogTypeConsume, CreatedAt: r.at, RequestId: r.ref, Content: r.content, Other: other}).Error)
}

func TestUSDRepriceDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db, versionQuery := openUSDUsageTestDB(t, dialect)
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Log("database version:", version)
			useRepriceTestDB(t, dialect, db, db)

			toolCall := `,"content_parts":[{"key":"{{name}} called {{count}} times, cost {{quota}}","params":{"name":"web_search","count":1,"quota":"$0.002512"}}]`
			for _, charge := range []repriceCharge{
				{ref: "req-a", group: "vip", model: "m1", list: "0.1968525", token: 11, channel: 1, rate: 2512, units: 24725, at: repriceHour + 10},
				{ref: "req-tool", group: "vip", model: "m1", list: "0.02", token: 11, channel: 2, rate: 2512, units: 2512, at: repriceHour + 20,
					content: "web_search called 1 times, cost $0.002512", extra: toolCall},
				{ref: "req-b", group: "base", model: "m2", list: "1.5", token: 12, channel: 1, rate: 400, units: 30000, at: repriceHour + 3700},
				// Rounded to the other side when it was charged.
				{ref: "req-off", group: "base", model: "m2", list: "0.01", token: 12, channel: 1, rate: 400, units: 201, at: repriceHour + 3710},
				{ref: "req-free", group: "vip", model: "m1", token: 11, channel: 1, rate: 2512, at: repriceHour + 30},
				{ref: "req-capped", group: "vip", model: "m1", list: "9", token: 11, channel: 1, rate: 2512, units: 70, at: repriceHour + 40},
				{ref: "req-gone", group: "gone", model: "m1", list: "0.1", token: 11, channel: 1, rate: 5000, units: 25000, at: repriceHour + 50},
				{ref: "req-late", group: "vip", model: "m1", list: "0.1", token: 11, channel: 1, rate: 2512, units: 12560, at: repriceHour + 7100},
			} {
				charge.version = 1
				charge.post(t)
			}
			require.NoError(t, SetUSDRates(repriceUser, 1, map[string]int{"vip": 2703, "base": 430}, "book"))
			repriceCharge{ref: "req-new", group: "vip", model: "m1", list: "0.1", token: 11, channel: 1, rate: 2703, version: 2, units: 13515, at: repriceHour + 60}.post(t)
			inFlight := USDQuote{TokenID: 11, Group: "vip", Model: "m1", RateBPS: 2703, Version: 2, PriceVersion: "book"}
			require.NoError(t, StartUSD(repriceUser, "req-open", 1000, inFlight))

			plan, err := PlanUSDReprice(repriceUser, 0, 0)
			require.NoError(t, err)
			assert.Zero(t, plan.Entries, "nothing is collected yet")
			require.NoError(t, collectUSDUsage(repriceHour+7500))
			assertUSDBooksBalance(t)
			before := readRepriceState(t)

			_, err = PlanUSDReprice(repriceUser, 10, 10)
			assert.ErrorIs(t, err, ErrUSDInvalid)
			_, err = PlanUSDReprice(4, 0, 0)
			assert.ErrorIs(t, err, ErrUSDConflict, "a customer without a USD account")
			plan, err = PlanUSDReprice(repriceUser, repriceHour+3600, repriceHour+3705)
			require.NoError(t, err)
			assert.Equal(t, []int{1, 32250 - 30000}, []int{plan.Entries, int(plan.Corrected - plan.Charged)}, "only the chosen time")

			plan, err = PlanUSDReprice(repriceUser, 0, 0)
			require.NoError(t, err)
			assert.Equal(t, repriceHour+7500-usdRepriceMargin, plan.Until, "the latest charges may still move")
			assert.Equal(t, 1, plan.Skipped)
			assert.Equal(t, []USDRepriceGroup{
				{Group: "base", OldRate: 400, NewRate: 430, Entries: 2, Charged: 30201, Corrected: 32465},
				{Group: "vip", OldRate: 2512, NewRate: 2703, Entries: 3, Charged: 27237, Corrected: 29308},
			}, plan.Groups)
			const difference = 32465 - 30201 + 29308 - 27237

			start := func(entries int, units int64) (*USDReprice, error) {
				return StartUSDReprice(repriceUser, 1, 0, plan.Until, plan.Version, entries, units)
			}
			_, err = start(5, difference+1)
			assert.ErrorIs(t, err, ErrUSDRepriceChanged)
			_, err = start(4, difference)
			assert.ErrorIs(t, err, ErrUSDRepriceChanged)
			_, err = StartUSDReprice(repriceUser, 1, 0, plan.Until, plan.Version-1, 5, difference)
			assert.ErrorIs(t, err, ErrUSDRepriceChanged)
			// The rates change after the plan was checked, before the account is locked.
			const ratesChange = "test:rates_change"
			require.NoError(t, db.Callback().Create().After("gorm:create").Register(ratesChange, func(tx *gorm.DB) {
				if tx.Statement.Table == "usd_reprices" {
					_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE usd_accounts SET version = version + 1").Error)
				}
			}))
			_, err = StartUSDReprice(repriceUser, 1, 0, plan.Until, plan.Version, 5, difference)
			assert.ErrorIs(t, err, ErrUSDRepriceChanged)
			require.NoError(t, db.Callback().Create().Remove(ratesChange))
			require.NoError(t, db.Model(&USDAccount{}).Where("user_id = ?", repriceUser).Update("balance", difference-1).Error)
			_, err = start(5, difference)
			assert.ErrorIs(t, err, ErrUSDInsufficient)
			require.NoError(t, db.Model(&USDAccount{}).Where("user_id = ?", repriceUser).Update("balance", before.Balance).Error)
			assert.Equal(t, before, readRepriceState(t), "a rejected start changes nothing")
			var leftover int64
			require.NoError(t, db.Model(&USDRepriceItem{}).Count(&leftover).Error)
			assert.Zero(t, leftover)

			// Of several confirmations at once only one is charged.
			var wait sync.WaitGroup
			jobs, failures := make([]*USDReprice, 4), make([]error, 4)
			for i := range jobs {
				wait.Go(func() { jobs[i], failures[i] = start(5, difference) })
			}
			wait.Wait()
			var job *USDReprice
			for i := range jobs {
				if failures[i] == nil {
					require.Nil(t, job)
					job = jobs[i]
					continue
				}
				assert.ErrorIs(t, failures[i], ErrUSDRepriceChanged)
			}
			require.NotNil(t, job)
			charged := readRepriceState(t)
			assert.Equal(t, before.Balance-difference, charged.Balance, "the difference is charged once, before the rewriting")
			assert.Equal(t, before.Charges, charged.Charges)
			wallets, err := USDWallets([]int{repriceUser})
			require.NoError(t, err)
			assert.EqualValues(t, 50_000_000-1000-charged.Balance, wallets[repriceUser].Spent, "1000 are held")
			assert.ErrorIs(t, RestoreUSDReprice(repriceUser, job.ID), ErrUSDRepriceChanged, "still being rewritten")
			ids, err := UnfinishedUSDReprices()
			require.NoError(t, err)
			assert.Equal(t, []int{job.ID}, ids)

			finishUSDReprice(t, job.ID)
			assertUSDBooksBalance(t)
			after := readRepriceState(t)
			assert.Equal(t, map[string]string{
				"req-a": "26605 at 2703", "req-tool": "2703 at 2703", "req-b": "32250 at 430", "req-off": "215 at 430", "req-free": "0 at 2703",
				"req-capped": "70 at 2512", "req-gone": "25000 at 5000", "req-late": "12560 at 2512", "req-new": "13515 at 2703",
			}, after.Charges)
			assert.Equal(t, `web_search called 1 times, cost $0.002703 {"billing_currency":"USD","group_ratio":0.2703,"usd_calculated_units":2703,"usd_rate_bps":2703,"user_group_ratio":0.2703`+
				strings.Replace(toolCall, "$0.002512", "$0.002703", 1)+`,"admin_info":{"use_channel":["2"]}}`, after.Logs["req-tool"])
			for _, untouched := range []string{"req-capped", "req-gone", "req-late", "req-new"} {
				assert.Equal(t, before.Logs[untouched], after.Logs[untouched])
			}
			assert.Equal(t, before.Usage["0 m1 vip 1"]+26605-24725, after.Usage["0 m1 vip 1"])
			assert.Equal(t, before.Usage["3600 m2 base 1"]+32465-30201, after.Usage["3600 m2 base 1"])
			assert.Equal(t, map[int]string{11: "8997929 left, 2071 used", 12: "8997736 left, 2264 used"}, after.Budgets)
			var correction USDEntry
			require.NoError(t, db.Where("kind = ?", "reprice").First(&correction).Error)
			assert.Equal(t, []int64{difference, -difference, charged.Balance}, []int64{correction.Amount, correction.Delta, correction.Balance})
			plan, err = PlanUSDReprice(repriceUser, 0, 0)
			require.NoError(t, err)
			assert.Zero(t, plan.Entries, "nothing is left to correct")

			// Restoring puts back every charge, log, usage and budget.
			assert.ErrorIs(t, RestoreUSDReprice(4, job.ID), ErrUSDRepriceChanged, "another customer")
			require.NoError(t, RestoreUSDReprice(repriceUser, job.ID))
			assert.ErrorIs(t, RestoreUSDReprice(repriceUser, job.ID), ErrUSDRepriceChanged)
			assert.Equal(t, before.Balance, readRepriceState(t).Balance)
			finishUSDReprice(t, job.ID)
			assertUSDBooksBalance(t)
			assert.Equal(t, before, readRepriceState(t))
			assert.ErrorIs(t, RestoreUSDReprice(repriceUser, job.ID), ErrUSDRepriceChanged)

			// It can be applied again, and lower rates return money.
			job, err = start(5, difference)
			require.NoError(t, err)
			finishUSDReprice(t, job.ID)
			assert.Equal(t, after, readRepriceState(t))
			require.NoError(t, SetUSDRates(repriceUser, 2, map[string]int{"vip": 1000}, "book"))
			plan, err = PlanUSDReprice(repriceUser, 0, 0)
			require.NoError(t, err)
			cheaper, err := StartUSDReprice(repriceUser, 1, 0, plan.Until, 3, plan.Entries, plan.Corrected-plan.Charged)
			require.NoError(t, err)
			finishUSDReprice(t, cheaper.ID)
			assertUSDBooksBalance(t)
			assert.Equal(t, after.Balance+plan.Charged-plan.Corrected, readRepriceState(t).Balance)
			assert.Equal(t, "9843 at 1000", readRepriceState(t).Charges["req-a"])
			assert.ErrorIs(t, RestoreUSDReprice(repriceUser, job.ID), ErrUSDRepriceChanged, "a later one builds on it")
			require.NoError(t, RestoreUSDReprice(repriceUser, cheaper.ID))
			finishUSDReprice(t, cheaper.ID)
			assert.Equal(t, after, readRepriceState(t))
			assertUSDBooksBalance(t)
			_, err = SettleUSD(repriceUser, "req-open", 900, inFlight, "0.005")
			require.NoError(t, err, "a request that was running all the time")
		})
	}
}

// A separate log database cannot take part in the transaction, so a batch may
// fail after its logs are written.
func TestUSDRepriceContinuesAfterFailure(t *testing.T) {
	db, _ := openUSDUsageTestDB(t, "sqlite")
	logDB, _ := openUSDUsageTestDB(t, "sqlite")
	useRepriceTestDB(t, "sqlite", db, logDB)
	for i := range usdRepriceBatch + 20 {
		repriceCharge{ref: fmt.Sprintf("req-%d", i), group: "vip", model: "m1", list: "0.1", token: 11, channel: 1, rate: 2512, version: 1, units: 12560, at: repriceHour + int64(i)}.post(t)
	}
	require.NoError(t, SetUSDRates(repriceUser, 1, map[string]int{"vip": 2703}, "book"))
	require.NoError(t, collectUSDUsage(repriceHour+7200))
	before := readRepriceState(t)
	plan, err := PlanUSDReprice(repriceUser, 0, 0)
	require.NoError(t, err)
	job, err := StartUSDReprice(repriceUser, 1, 0, plan.Until, 2, usdRepriceBatch+20, (usdRepriceBatch+20)*(13515-12560))
	require.NoError(t, err)

	cursor := func(until int64) {
		require.NoError(t, db.Model(&USDUsageCursor{}).Where("id = 1").Update("collected_until", until).Error)
	}
	cursor(repriceHour + 300)
	for range 2 {
		_, err = ContinueUSDReprice(job.ID)
		require.ErrorIs(t, err, errUSDUsagePending)
	}
	failed := readRepriceState(t)
	assert.NotEqual(t, before.Logs, failed.Logs, "these are written already")
	assert.Equal(t, before.Charges, failed.Charges)
	assert.Equal(t, before.Usage, failed.Usage)

	cursor(repriceHour + 7200)
	finished, err := ContinueUSDReprice(job.ID)
	require.NoError(t, err)
	assert.False(t, finished)
	jobs, err := ListUSDReprices(repriceUser, 5)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, usdRepriceBatch, jobs[0].Rewritten)
	finishUSDReprice(t, job.ID)
	assertUSDBooksBalance(t)
	jobs, err = ListUSDReprices(repriceUser, 5)
	require.NoError(t, err)
	assert.Equal(t, []any{USDRepriceApplied, usdRepriceBatch + 20}, []any{jobs[0].Status, jobs[0].Rewritten})

	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeClickHouse)
	_, err = PlanUSDReprice(repriceUser, 0, 0)
	assert.ErrorIs(t, err, ErrUSDRepriceUnavailable)
}
