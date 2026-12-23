package model

import (
	"fmt"
	"os"
	"path/filepath"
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

// TestBalanceMonitorSpendDatabaseMatrix 验证余额监控的建表、JSON 渠道绑定和
// 按采样点估算消耗的查询在 SQLite / MySQL / PostgreSQL 上的行为一致。
func TestBalanceMonitorSpendDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "balance-monitor.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			prefix := fmt.Sprintf("bm_%s_", dialect)
			db, err := gorm.Open(driver, &gorm.Config{
				NamingStrategy: schema.NamingStrategy{TablePrefix: prefix},
			})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousLogDB, previousType := DB, LOG_DB, common.MainDatabaseType()
			DB, LOG_DB = db, db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				DB, LOG_DB = previousDB, previousLogDB
				common.SetMainDatabaseType(previousType)
				assert.NoError(t, sqlDB.Close())
			})

			require.NoError(t, db.Migrator().DropTable(&BalanceMonitorSnapshot{}, &BalanceMonitorSite{}, &Channel{}))
			require.NoError(t, db.AutoMigrate(&BalanceMonitorSite{}, &BalanceMonitorSnapshot{}, &Channel{}))
			// 第二次迁移必须无副作用，保证应用重启不会反复改表。
			require.NoError(t, db.AutoMigrate(&BalanceMonitorSite{}, &BalanceMonitorSnapshot{}))

			site := &BalanceMonitorSite{
				Name:    "matrix-" + dialect,
				BaseUrl: "https://upstream.example.com",
				Kind:    BalanceMonitorKindNewAPI,
				Unit:    "cny",
				Enabled: true,
			}
			require.NoError(t, site.SetChannelIds([]int{7, 8, 7, 0}))
			require.NoError(t, site.Insert())

			reloaded, err := GetBalanceMonitorSiteById(site.Id)
			require.NoError(t, err)
			assert.Equal(t, []int{7, 8}, reloaded.GetChannelIds(), "channel ids must round-trip through the JSON column")
			require.NoError(t, UpdateBalanceMonitorSiteChannelIds(site.Id, []int{7, 8, 9}))
			reloaded, err = GetBalanceMonitorSiteById(site.Id)
			require.NoError(t, err)
			assert.Equal(t, []int{7, 8, 9}, reloaded.GetChannelIds(), "auto-discovery appends channels through the JSON column")

			customURL, defaultURL := "https://api.upstream.example.com", ""
			for _, channel := range []*Channel{
				{Id: 7, Name: "custom address", Key: "sk-custom", Status: common.ChannelStatusEnabled, BaseURL: &customURL},
				{Id: 8, Name: "default address", Key: "sk-default", Status: common.ChannelStatusEnabled, BaseURL: &defaultURL},
				{Id: 9, Name: "disabled", Key: "sk-disabled", Status: common.ChannelStatusManuallyDisabled, BaseURL: &customURL},
			} {
				require.NoError(t, db.Create(channel).Error)
			}
			channels, err := GetEnabledChannelsWithBaseURL()
			require.NoError(t, err)
			require.Len(t, channels, 1, "only enabled channels with their own upstream address are discovered")
			assert.Equal(t, 7, channels[0].Id)
			assert.Equal(t, customURL, *channels[0].BaseURL)
			assert.Empty(t, channels[0].Key, "discovery never loads channel keys")

			base := int64(1_700_000_000)
			samples := []*BalanceMonitorSnapshot{
				{SiteId: site.Id, Ts: base, Ok: true, Balance: 100},
				{SiteId: site.Id, Ts: base + 300, Ok: true, Balance: 90},
				{SiteId: site.Id, Ts: base + 600, Ok: false, Balance: 0},
				{SiteId: site.Id, Ts: base + 900, Ok: true, Balance: 120},
				{SiteId: site.Id, Ts: base + 900 + BalanceMonitorMaxGapSeconds + 1, Ok: true, Balance: 20},
			}
			for _, sample := range samples {
				require.NoError(t, InsertBalanceMonitorSnapshot(sample))
			}

			spend, err := GetBalanceMonitorSpend(site.Id, base, samples[len(samples)-1].Ts)
			require.NoError(t, err)
			assert.InDelta(t, 10, spend.Spend, 1e-9, "balance drop counts as spend")
			assert.InDelta(t, 30, spend.TopUp, 1e-9, "balance rise counts as top-up, not cost")
			assert.Equal(t, 4, spend.Samples)
			assert.Equal(t, int64(900), spend.Covered, "failed samples are skipped and gaps beyond the limit are excluded")
			assert.Equal(t, base, spend.FirstTs)
			assert.Equal(t, samples[len(samples)-1].Ts, spend.LastTs)
			assert.Equal(t, []BalanceMonitorRange{{Start: base + 300, End: base + 900}}, spend.TopUpRanges, "only the interval with a balance rise is a top-up range")
			assert.Equal(t, []BalanceMonitorRange{{Start: base, End: base + 900}}, spend.Ranges,
				"adjacent covered intervals merge and the over-limit gap is not a revenue range")

			earlier, err := GetBalanceMonitorSpend(site.Id, base, base+300)
			require.NoError(t, err)
			assert.Equal(t, 2, earlier.Samples, "samples after the end of the time range are left out")
			assert.InDelta(t, 10, earlier.Spend, 1e-9)
			assert.Zero(t, earlier.TopUp, "the top-up after the end of the time range is not counted")
			assert.Equal(t, []BalanceMonitorRange{{Start: base, End: base + 300}}, earlier.Ranges)

			other := &BalanceMonitorSite{Name: "other-" + dialect, BaseUrl: "https://other.example.com", Kind: BalanceMonitorKindNewAPI, Unit: "cny"}
			require.NoError(t, other.Insert())
			require.NoError(t, InsertBalanceMonitorSnapshot(&BalanceMonitorSnapshot{SiteId: other.Id, Ts: base, Ok: true, Balance: 100}))
			const siteRate = 7.3
			for _, step := range []struct {
				name      string
				cnyPerUsd float64
				spend     float64
			}{
				{"a recharge price re-prices the samples already taken at the site rate", 3, 10 * 3 / siteRate},
				{"saving the same price again leaves the samples alone", 3, 10 * 3 / siteRate},
				{"clearing the price goes back to the site rate", 0, 10},
			} {
				reloaded, err = GetBalanceMonitorSiteById(site.Id)
				require.NoError(t, err)
				reloaded.CnyPerUsd = step.cnyPerUsd
				require.NoError(t, reloaded.Update(siteRate))
				reloaded, err = GetBalanceMonitorSiteById(site.Id)
				require.NoError(t, err)
				assert.Equal(t, step.cnyPerUsd, reloaded.CnyPerUsd)
				// 新采样按新价格入库，和上一条成功采样的余额（20 按站内汇率算）相同，不应多出消耗。
				latest := &BalanceMonitorSnapshot{SiteId: site.Id, Ts: samples[len(samples)-1].Ts + 300, Ok: true, Balance: 20 * reloaded.CNYFactor(siteRate) / siteRate}
				require.NoError(t, InsertBalanceMonitorSnapshot(latest))
				repriced, err := GetBalanceMonitorSpend(site.Id, base, latest.Ts)
				require.NoError(t, err)
				assert.InDelta(t, step.spend, repriced.Spend, 1e-6, step.name)
				assert.InDelta(t, 3*step.spend, repriced.TopUp, 1e-6, step.name)
				require.NoError(t, db.Delete(latest).Error)
			}
			untouched, err := GetBalanceMonitorSnapshots(other.Id, base, base)
			require.NoError(t, err)
			require.Len(t, untouched, 1)
			assert.InDelta(t, 100, untouched[0].Balance, 1e-9, "another upstream keeps its samples")
			require.NoError(t, db.Unscoped().Delete(other).Error)

			require.NoError(t, DeleteBalanceMonitorSiteById(site.Id))
			var snapshotCount int64
			require.NoError(t, DB.Model(&BalanceMonitorSnapshot{}).Where("site_id = ?", site.Id).Count(&snapshotCount).Error)
			assert.Zero(t, snapshotCount, "deleting a site removes its samples")
			_, err = GetBalanceMonitorSiteById(site.Id)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			withDeleted, err := GetBalanceMonitorSitesWithDeleted()
			require.NoError(t, err)
			require.Len(t, withDeleted, 1)
			assert.True(t, withDeleted[0].DeletedAt.Valid, "a deleted site stays visible to auto-discovery so it is not added back")
		})
	}
}

// TestSumBalanceMonitorChannelQuota 验证消费减退款、只统计覆盖时间段和渠道过滤，
// 以及美元客户的金额单独汇总，在各种日志数据库上一致。
func TestSumBalanceMonitorChannelQuota(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "balance-monitor-logs.db"))
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			// 只用专门的测试库，已有日志表就停下，不覆盖。
			require.False(t, db.Migrator().HasTable(&Log{}))
			require.False(t, db.Migrator().HasTable(&USDAccount{}))
			previousDB, previousLogDB, previousLogType := DB, LOG_DB, common.LogDatabaseType()
			DB, LOG_DB = db, db
			common.SetLogDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				DB, LOG_DB = previousDB, previousLogDB
				common.SetLogDatabaseType(previousLogType)
				assert.NoError(t, db.Migrator().DropTable(&Log{}, &USDAccount{}))
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.AutoMigrate(&Log{}, &USDAccount{}))

			const usdUser = 3
			usdLog := func(units string) string {
				return `{"billing_currency":"USD","usd_calculated_units":` + units + `,"usd_rate_bps":5000}`
			}
			require.NoError(t, db.Create(&[]Log{
				{ChannelId: 7, Type: LogTypeConsume, Quota: 100, CreatedAt: 1000},
				{ChannelId: 7, Type: LogTypeRefund, Quota: 30, CreatedAt: 1100},
				{ChannelId: 7, Type: LogTypeConsume, Quota: 50, CreatedAt: 900},
				{ChannelId: 7, Type: LogTypeConsume, Quota: 40, CreatedAt: 1300},
				{ChannelId: 8, Type: LogTypeConsume, Quota: 10, CreatedAt: 1000},
				{ChannelId: 8, Type: LogTypeConsume, Quota: 1, CreatedAt: 1200},
				{ChannelId: 8, Type: LogTypeConsume, Quota: 5, CreatedAt: 2000},
				{ChannelId: 9, Type: LogTypeError, Quota: 999, CreatedAt: 1000},
			}).Error)

			ranges := []BalanceMonitorRange{{Start: 1000, End: 1200}, {Start: 1900, End: 2100}}
			siteCurrency := map[int]BalanceMonitorChannelQuota{
				7: {ChannelId: 7, Quota: 70, Requests: 1},
				8: {ChannelId: 8, Quota: 15, Requests: 2},
			}
			got, err := SumBalanceMonitorChannelQuota([]int{7, 8, 9}, ranges)
			require.NoError(t, err)
			assert.Equal(t, siteCurrency, got, "refunds are subtracted; range ends are exclusive; rows inside a sampling gap and other log types are ignored")

			require.NoError(t, db.Create(&USDAccount{UserID: usdUser, Rates: map[string]int{}}).Error)
			require.NoError(t, db.Create(&[]Log{
				{UserId: usdUser, ChannelId: 7, Type: LogTypeConsume, CreatedAt: 1000, Other: usdLog("18323")},
				{UserId: usdUser, ChannelId: 7, Type: LogTypeConsume, CreatedAt: 1950, Other: `{"usd_calculated_units":7}`},
				{UserId: usdUser, ChannelId: 7, Type: LogTypeConsume, CreatedAt: 1950, Other: usdLog("0")},
				{UserId: usdUser, ChannelId: 7, Type: LogTypeConsume, CreatedAt: 1200, Other: usdLog("5000")},
				{UserId: usdUser, ChannelId: 7, Type: LogTypeError, CreatedAt: 1000, Other: usdLog("5000")},
				// 切换前的日志：按站内货币计费，其中一条没有产生费用。
				{UserId: usdUser, ChannelId: 8, Type: LogTypeConsume, Quota: 20, CreatedAt: 1000, Other: `{"billing_source":"wallet"}`},
				{UserId: usdUser, ChannelId: 8, Type: LogTypeConsume, CreatedAt: 1000},
				// 只有美元客户用过的渠道。
				{UserId: usdUser, ChannelId: 9, Type: LogTypeConsume, CreatedAt: 1100, Other: usdLog("2147483647")},
				{UserId: usdUser, ChannelId: 9, Type: LogTypeConsume, CreatedAt: 1100, Other: usdLog("2147483647")},
			}).Error)
			got, err = SumBalanceMonitorChannelQuota([]int{7, 8, 9}, ranges)
			require.NoError(t, err)
			assert.Equal(t, map[int]BalanceMonitorChannelQuota{
				7: {ChannelId: 7, Quota: 70, Requests: 4, USDRequests: 3, USDUnits: 18330},
				8: {ChannelId: 8, Quota: 35, Requests: 4, USDRequests: 1},
				9: {ChannelId: 9, Requests: 2, USDRequests: 2, USDUnits: 4294967294},
			}, got, "dollars are summed apart from the site currency, over the same ranges")

			// 使用日志页的用量统计按同样的口径取美元，并跟着筛选条件走。
			stat, err := SumUsedQuota(LogTypeUnknown, 1000, 2000, "", "", "", 0, "")
			require.NoError(t, err)
			assert.Equal(t, Stat{Quota: 176, USDUnits: 18330 + 5000 + 4294967294}, stat)
			stat, err = SumUsedQuota(LogTypeUnknown, 1000, 1199, "", "", "", 7, "")
			require.NoError(t, err)
			assert.Equal(t, Stat{Quota: 100, USDUnits: 18323}, stat)

			empty, err := SumBalanceMonitorChannelQuota([]int{7}, nil)
			require.NoError(t, err)
			assert.Empty(t, empty, "no covered range means no revenue")
		})
	}
}
