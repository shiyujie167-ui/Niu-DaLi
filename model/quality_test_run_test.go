package model

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

// A full test record runs to megabytes of evidence, past the 64 KiB that a
// plain text column holds on MySQL. Its table must migrate again without
// change on every start.
func TestQualityTestRunDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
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
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "quality_run_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousType := DB, common.MainDatabaseType()
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				assert.NoError(t, sqlDB.Close())
			})
			versionSQL := "SELECT version()"
			if dialect == "sqlite" {
				versionSQL = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("database version: %s", version)
			if dialect == "postgres" {
				db = db.Begin()
				require.NoError(t, db.Error)
				t.Cleanup(func() { assert.NoError(t, db.Rollback().Error) })
				schemaName := fmt.Sprintf("quality_run_test_%d", time.Now().UnixNano())
				require.NoError(t, db.Exec("CREATE SCHEMA ?", clause.Table{Name: schemaName}).Error)
				require.NoError(t, db.Exec("SET LOCAL search_path TO ?", clause.Table{Name: schemaName}).Error)
			} else {
				t.Cleanup(func() { assert.NoError(t, db.Migrator().DropTable(&QualityTestRun{})) })
			}
			DB = db

			// A second start finds the table as the first one left it.
			require.NoError(t, db.AutoMigrate(&QualityTestRun{}))
			columns, err := db.Migrator().ColumnTypes(&QualityTestRun{})
			require.NoError(t, err)
			require.NoError(t, db.AutoMigrate(&QualityTestRun{}))
			again, err := db.Migrator().ColumnTypes(&QualityTestRun{})
			require.NoError(t, err)
			require.Equal(t, len(columns), len(again))
			for i := range columns {
				assert.Equal(t, columns[i].DatabaseTypeName(), again[i].DatabaseTypeName(), columns[i].Name())
			}
			for _, index := range []string{"idx_quality_run_test_quality_test_runs_created_at", "idx_quality_run_test_quality_test_runs_source", "idx_quality_run_test_quality_test_runs_level"} {
				assert.True(t, db.Migrator().HasIndex(&QualityTestRun{}, index), index)
			}

			result := `{"checks":"` + strings.Repeat("证据 evidence ", 40000) + `"}`
			run := QualityTestRun{CreatedAt: 1765353600, Source: QualityTestSourceVisitor, Endpoint: "https://relay.example.com/v1/messages", Model: "claude-opus-5-5", Level: "genuine", Score: 94, Coverage: 97, Result: LongText(result)}
			require.Greater(t, len(result), 64<<10)
			require.NoError(t, SaveQualityTestRun(&run))
			require.Positive(t, run.Id)

			var saved QualityTestRun
			require.NoError(t, db.First(&saved, run.Id).Error)
			assert.Equal(t, run, saved)
		})
	}
}
