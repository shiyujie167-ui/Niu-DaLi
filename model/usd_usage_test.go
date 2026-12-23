package model

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	sqlmysql "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// TestUSDUsageDatabaseMatrix follows USD charges from the logs to the dashboard
// and the channel list, starting with a database of the previous release.
func TestUSDUsageDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db, versionQuery := openUSDUsageTestDB(t, dialect)
			previousTables := []any{&Channel{}, &Ability{}, &Token{}, &Log{}, &QuotaData{}, &USDAccount{}, &USDEntry{}}
			tables := append([]any{&USDUsage{}, &USDUsageCursor{}}, previousTables...)
			previousDB, previousLogDB := DB, LOG_DB
			previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
			DB, LOG_DB = db, db
			common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
			initCol()
			t.Cleanup(func() {
				DB, LOG_DB = previousDB, previousLogDB
				common.SetDatabaseTypes(previousType, previousLogType)
				initCol()
			})
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Log("database version:", version)

			require.NoError(t, db.AutoMigrate(previousTables...))
			require.NoError(t, db.Migrator().DropColumn(&Channel{}, "used_usd_units"))
			for id, name := range map[int]string{1: "east", 2: "west"} {
				require.NoError(t, db.Omit("used_usd_units").Create(&Channel{Id: id, Name: name, Key: "sk-" + name, UsedQuota: 70, Status: common.ChannelStatusEnabled}).Error)
			}
			// Startup migrates every time.
			for range 3 {
				require.NoError(t, db.AutoMigrate(tables...))
			}
			assert.Equal(t, map[int]int64{1: 0, 2: 0}, usedUSDUnits(t))

			const usdUser, cnyUser, hour = 3, 4, int64(1_700_002_800)
			charge := func(at int64, model string, channel int, units int64) Log {
				return Log{UserId: usdUser, Username: "dollar", TokenId: 11, Group: "vip", ModelName: model, ChannelId: channel,
					Type: LogTypeConsume, CreatedAt: at, Other: fmt.Sprintf(`{"billing_currency":"USD","usd_calculated_units":%d}`, units)}
			}
			require.NoError(t, collectUSDUsage(hour), "nobody pays in USD yet")
			require.NoError(t, db.Create(&USDAccount{UserID: usdUser, Rates: map[string]int{}}).Error)
			require.NoError(t, collectUSDUsage(hour), "nothing is charged yet")
			spentEarly, err := USDUsageByToken(usdUser, []int{11})
			require.NoError(t, err, "no collection has run yet")
			assert.Empty(t, spentEarly)
			require.NoError(t, db.Create(&USDEntry{UserID: usdUser, Kind: "credit", Amount: 1, Delta: 1, Balance: 1, CreatedAt: hour + 10}).Error)
			unpriced := charge(hour+30, "model-a", 1, 0)
			unpriced.Other = `{"billing_source":"wallet"}`
			failed := charge(hour+30, "model-a", 1, 999)
			failed.Type = LogTypeError
			siteCurrency := charge(hour+30, "model-a", 1, 999)
			siteCurrency.UserId, siteCurrency.Username, siteCurrency.Quota = cnyUser, "yuan", 40
			require.NoError(t, db.Create(&[]Log{
				charge(hour+20, "model-a", 1, 300), charge(hour+40, "model-a", 1, 7), charge(hour+40, "model-a", 2, 50),
				charge(hour+50, "model-free", 2, 0), charge(hour+3600, "model-a", 1, 4_294_967_294), charge(hour+7300, "model-b", 2, 5),
				unpriced, failed, siteCurrency,
			}).Error)

			// The first run goes back to the first charge and stops short of until.
			require.NoError(t, collectUSDUsage(hour+7300))
			assert.Equal(t, map[int]int64{1: 4_294_967_601, 2: 50}, usedUSDUnits(t))
			var usage []USDUsage
			require.NoError(t, db.Order("created_at, channel_id").Find(&usage).Error)
			for i := range usage {
				usage[i].ID = 0
			}
			row := USDUsage{UserID: usdUser, Username: "dollar", ModelName: "model-a", CreatedAt: hour, UseGroup: "vip", TokenID: 11, ChannelID: 1, USDUnits: 307}
			west, later := row, row
			west.ChannelID, west.USDUnits = 2, 50
			later.CreatedAt, later.USDUnits = hour+3600, 4_294_967_294
			assert.Equal(t, []USDUsage{row, west, later}, usage)

			// Later runs, here on several nodes at once, only add what is new.
			require.NoError(t, db.Create(&[]Log{charge(hour+7400, "model-b", 2, 6)}).Error)
			var wait sync.WaitGroup
			failures := make([]error, 6)
			for i := range failures {
				wait.Go(func() { failures[i] = collectUSDUsage(hour + 7500) })
			}
			wait.Wait()
			for _, failure := range failures {
				assert.NoError(t, failure)
			}
			require.NoError(t, collectUSDUsage(hour+7500))
			require.NoError(t, collectUSDUsage(hour+100), "a clock that is behind")
			require.NoError(t, db.Create(&[]Log{charge(hour+7600, "model-b", 2, 9)}).Error)
			require.NoError(t, collectUSDUsage(hour+7700))
			assert.Equal(t, map[int]int64{1: 4_294_967_601, 2: 70}, usedUSDUnits(t))
			var rows int64
			require.NoError(t, db.Model(&USDUsage{}).Count(&rows).Error)
			assert.EqualValues(t, 4, rows, "the same hour stays one row")

			// An edit of a channel read earlier does not put the old total back.
			edited, err := GetChannelById(1, true)
			require.NoError(t, err)
			require.EqualValues(t, 4_294_967_601, edited.UsedUSDUnits)
			edited.Name, edited.UsedUSDUnits = "east 2", 1
			require.NoError(t, edited.Update())
			require.NoError(t, db.Save(edited).Error)
			assert.Equal(t, map[int]int64{1: 4_294_967_601, 2: 70}, usedUSDUnits(t))

			// What a key was charged is the collected part plus the entries that
			// are not collected yet.
			settled := func(token int, at, units int64) USDEntry {
				reference := fmt.Sprintf("req-%d-%d", token, at)
				return USDEntry{UserID: usdUser, Kind: "settle", Reference: reference, JournalKey: reference, Amount: units, CreatedAt: at, USDQuote: USDQuote{TokenID: token}}
			}
			other := settled(11, hour+7800, 999)
			other.UserID, other.JournalKey = cnyUser, "other-user"
			reserved := settled(11, hour+7801, 999)
			reserved.Kind = "reserve"
			require.NoError(t, db.Create(&[]USDEntry{
				settled(11, hour+7600, 9), settled(11, hour+7700, 4), settled(11, hour+7750, 3), settled(12, hour+7750, 8), other, reserved,
			}).Error)
			spent, err := USDUsageByToken(usdUser, []int{11, 12, 13})
			require.NoError(t, err)
			assert.Equal(t, map[int]int64{11: 4_294_967_678, 12: 8}, spent)
			spent, err = USDUsageByToken(usdUser, nil)
			require.NoError(t, err)
			assert.Empty(t, spent)

			require.NoError(t, db.Create(&Token{Id: 11, UserId: usdUser, Key: "sk-token", Name: "primary"}).Error)
			seen := QuotaData{UserID: usdUser, Username: "dollar", ModelName: "model-a", CreatedAt: hour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Count: 2, TokenUsed: 20}
			sibling, yuan := seen, seen
			sibling.NodeName, sibling.Count = "node-b", 1
			yuan.UserID, yuan.Username, yuan.Quota = cnyUser, "yuan", 40
			require.NoError(t, db.Create(&[]QuotaData{seen, sibling, yuan}).Error)

			end := hour + 9000
			yuanRow := QuotaData{UserID: cnyUser, Username: "yuan", ModelName: "model-a", CreatedAt: hour, Count: 2, Quota: 40, TokenUsed: 20}
			dollarRows := []QuotaData{
				{UserID: usdUser, Username: "dollar", ModelName: "model-a", CreatedAt: hour, Count: 3, TokenUsed: 40, USDUnits: 357},
				{UserID: usdUser, Username: "dollar", ModelName: "model-a", CreatedAt: hour + 3600, USDUnits: 4_294_967_294},
				{UserID: usdUser, Username: "dollar", ModelName: "model-b", CreatedAt: hour + 7200, USDUnits: 20},
			}
			assertRows := func(want []QuotaData, got []*QuotaData, err error) {
				t.Helper()
				require.NoError(t, err)
				values := make([]QuotaData, len(got))
				for i := range got {
					values[i] = *got[i]
				}
				assert.ElementsMatch(t, want, values)
			}
			got, err := GetQuotaDataByUserId(usdUser, hour, end)
			assertRows(dollarRows, got, err)
			got, err = GetAllQuotaDates(hour, end, "dollar")
			assertRows(dollarRows, got, err)
			got, err = GetQuotaDataByUserId(cnyUser, hour, end)
			assertRows([]QuotaData{yuanRow}, got, err)
			body, err := common.Marshal(got)
			require.NoError(t, err)
			assert.NotContains(t, string(body), "usd", "the answer to other customers stays as it was")
			got, err = GetAllQuotaDates(hour, hour+3600, "")
			assertRows([]QuotaData{
				{ModelName: "model-a", CreatedAt: hour, Count: 5, Quota: 40, TokenUsed: 60, USDUnits: 357},
				{ModelName: "model-a", CreatedAt: hour + 3600, USDUnits: 4_294_967_294},
			}, got, err)
			got, err = GetQuotaDataGroupByUser(hour, hour)
			assertRows([]QuotaData{
				{Username: "dollar", CreatedAt: hour, Count: 3, TokenUsed: 40, USDUnits: 357},
				{Username: "yuan", CreatedAt: hour, Count: 2, Quota: 40, TokenUsed: 20},
			}, got, err)

			flowUnits := func(username string, userID, role int) map[string]int64 {
				t.Helper()
				flows, err := GetFlowQuotaData(hour, hour, username, userID, role)
				require.NoError(t, err)
				units := make(map[string]int64)
				for _, flow := range flows {
					units[flow.Username+"/"+flow.NodeName+"/"+flow.ChannelName+"/"+flow.TokenName] += flow.USDUnits
				}
				return units
			}
			// Two nodes share the 307 by their requests; the channel without
			// dashboard data keeps its own row.
			assert.Equal(t, map[string]int64{"yuan/node-a/east 2/primary": 0, "dollar/node-a/east 2/primary": 205, "dollar/node-b/east 2/primary": 102, "dollar//west/primary": 50},
				flowUnits("", 0, common.RoleRootUser))
			assert.Equal(t, map[string]int64{"dollar//east 2/": 307, "dollar//west/": 50}, flowUnits("dollar", 0, common.RoleAdminUser))
			assert.Equal(t, map[string]int64{"dollar///": 357, "yuan///": 0}, flowUnits("", 0, common.RoleViewerUser))
			assert.Equal(t, map[string]int64{"///primary": 357}, flowUnits("", usdUser, common.RoleCommonUser))
			assert.Equal(t, map[string]int64{"///primary": 0}, flowUnits("", cnyUser, common.RoleCommonUser))
		})
	}
}

// openUSDUsageTestDB opens a database of its own: the queries name the tables
// they read, so a prefix would not keep the test apart from other data.
func openUSDUsageTestDB(t *testing.T, dialect string) (db *gorm.DB, versionQuery string) {
	t.Helper()
	open := func(driver gorm.Dialector) *gorm.DB {
		db, err := gorm.Open(driver, &gorm.Config{})
		require.NoError(t, err)
		pool, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, pool.Close()) })
		return db
	}
	if dialect == "sqlite" {
		path := filepath.Join(t.TempDir(), "usage.db")
		return open(sqlite.Open(path + "?_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_txlock=immediate")), "SELECT sqlite_version()"
	}
	variable := "TEST_" + strings.ToUpper(dialect) + "_DSN"
	dsn := os.Getenv(variable)
	if dsn == "" {
		t.Skip(variable + " not configured")
	}
	name := fmt.Sprintf("usd_usage_test_%d", time.Now().UnixNano())
	var driver, isolated gorm.Dialector
	if dialect == "mysql" {
		config, err := sqlmysql.ParseDSN(dsn)
		require.NoError(t, err)
		config.DBName = name
		driver, isolated = mysql.Open(dsn), mysql.Open(config.FormatDSN())
	} else {
		config, err := url.Parse(dsn)
		require.NoError(t, err)
		config.Path = "/" + name
		driver, isolated = postgres.Open(dsn), postgres.Open(config.String())
	}
	server := open(driver)
	require.NoError(t, server.Exec("CREATE DATABASE "+name).Error)
	t.Cleanup(func() { assert.NoError(t, server.Exec("DROP DATABASE "+name).Error) })
	return open(isolated), "SELECT version()"
}

func usedUSDUnits(t *testing.T) map[int]int64 {
	t.Helper()
	var channels []Channel
	require.NoError(t, DB.Find(&channels).Error)
	units := make(map[int]int64)
	for _, channel := range channels {
		assert.EqualValues(t, 70, channel.UsedQuota)
		units[channel.Id] = channel.UsedUSDUnits
	}
	return units
}
