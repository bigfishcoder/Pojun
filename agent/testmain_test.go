package agent

import (
	"database/sql"
	"os"
	"testing"

	"github.com/chu0119/pojun/config"
	"github.com/chu0119/pojun/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestMain acquires a PostgreSQL advisory lock (7337741002) for the entire
// agent test suite so cross-package DELETE cleanup races with db/server
// packages are avoided when running `go test ./...`.
//
// 锁与连接都指向测试库（pojun_test）：服务本体在用的库不被测试读写。
func TestMain(m *testing.M) {
	dsn, err := config.TestDatabaseDSN()
	if err != nil {
		os.Exit(m.Run())
	}
	if d, err := db.Open(dsn); err == nil {
		_ = d.Close()
	} else {
		os.Exit(m.Run())
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741002)`); err != nil {
		os.Exit(m.Run())
	}
	defer conn.Exec(`SELECT pg_advisory_unlock(7337741002)`) //nolint:errcheck
	os.Exit(m.Run())
}
