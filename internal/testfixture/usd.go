// Package testfixture provides isolated database fixtures for Go tests only.
package testfixture

import (
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// USDGuard provides only the columns read by the rollback build. It does not
// migrate, clear or seed existing tables. Use only on isolated test databases.
func USDGuard(db *gorm.DB) error {
	if err := db.Exec("CREATE TABLE IF NOT EXISTS usd_accounts (user_id BIGINT PRIMARY KEY)").Error; err != nil {
		return err
	}
	return db.Exec("CREATE TABLE IF NOT EXISTS usd_entries (user_id BIGINT NOT NULL)").Error
}

// OpenUSDGuard provisions a test database before InitDB checks readiness.
// Keep this connection alive for shared in-memory SQLite until test cleanup.
// The caller supplies the fixture's own path and test DSN, never a live DSN.
func OpenUSDGuard(t testing.TB, sqlitePath, testDSN string) *gorm.DB {
	t.Helper()
	var driver gorm.Dialector
	switch {
	case testDSN == "" || strings.HasPrefix(testDSN, "local"):
		driver = sqlite.Open(sqlitePath)
	case strings.HasPrefix(testDSN, "postgres://"), strings.HasPrefix(testDSN, "postgresql://"):
		driver = postgres.Open(testDSN)
	default:
		driver = mysql.Open(testDSN)
	}
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, USDGuard(db))
	return db
}
