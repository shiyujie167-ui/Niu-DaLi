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

// TestSumBalanceMonitorChannelQuota 验证消费减退款、只统计覆盖时间段和渠道过滤。
func TestSumBalanceMonitorChannelQuota(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "balance-monitor-logs.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	previousLogDB := LOG_DB
	LOG_DB = db
	t.Cleanup(func() {
		LOG_DB = previousLogDB
		assert.NoError(t, sqlDB.Close())
	})

	require.NoError(t, db.Exec("CREATE TABLE logs (id INTEGER PRIMARY KEY, channel_id INTEGER, type INTEGER, quota INTEGER, created_at INTEGER)").Error)
	rows := []struct {
		channelId int
		logType   int
		quota     int64
		createdAt int64
	}{
		{7, LogTypeConsume, 100, 1000},
		{7, LogTypeRefund, 30, 1100},
		{7, LogTypeConsume, 50, 900},
		{7, LogTypeConsume, 40, 1300},
		{8, LogTypeConsume, 10, 1000},
		{8, LogTypeConsume, 1, 1200},
		{8, LogTypeConsume, 5, 2000},
		{9, 5, 999, 1000},
	}
	for _, row := range rows {
		require.NoError(t, db.Exec(
			"INSERT INTO logs (channel_id, type, quota, created_at) VALUES (?, ?, ?, ?)",
			row.channelId, row.logType, row.quota, row.createdAt,
		).Error)
	}

	ranges := []BalanceMonitorRange{{Start: 1000, End: 1200}, {Start: 1900, End: 2100}}
	got, err := SumBalanceMonitorChannelQuota([]int{7, 8, 9}, ranges)
	require.NoError(t, err)
	assert.Len(t, got, 2)
	assert.Equal(t, int64(70), got[7].Quota, "refunds are subtracted; rows before a range or inside a sampling gap are ignored")
	assert.Equal(t, int64(1), got[7].Requests)
	assert.Equal(t, int64(15), got[8].Quota, "every covered range counts and range ends are exclusive")
	assert.Equal(t, int64(2), got[8].Requests)
	_, ok := got[9]
	assert.False(t, ok, "non consume/refund log types are ignored")

	empty, err := SumBalanceMonitorChannelQuota([]int{7}, nil)
	require.NoError(t, err)
	assert.Empty(t, empty, "no covered range means no revenue")
}
