package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/chu0119/pojun/config"
	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// resetTestDatabase 清空并重建测试库。
//
// 实现上先连 postgres 维护库把目标库 DROP 掉（带了 WITH FORCE 会踢掉残留连接），
// 再交给 db.Open 的 ensureDatabase 重建 + 铺 schema。库名从 DSN 里解析出来，
// 只允许动 pojun_test / pojun_test_* —— 防止误连生产库时把真实数据删了。
func resetTestDatabase(dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return err
	}
	name := cfg.Database
	if name != config.TestDatabaseName && !strings.HasPrefix(name, config.TestDatabaseName+"_") {
		return fmt.Errorf("拒绝重建 %q：只允许重建 %s 及其派生库", name, config.TestDatabaseName)
	}
	adminCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return err
	}
	adminCfg.Database = "postgres"
	// 用 database/sql 包一层会走连接池并带上默认的 RuntimeParams；直接连一条
	// 裸连接更可控——DROP DATABASE 不能在目标库自身的会话里执行（55006）。
	conn, err := pgx.ConnectConfig(context.Background(), adminCfg)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	// 库可能还不存在，DROP 报不存在属正常。
	if _, err := conn.Exec(context.Background(),
		`DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`); err != nil {
		return err
	}
	return nil
}

// TestMain acquires a PostgreSQL advisory lock (7337741002) for the entire
// db test suite. Packages agent and server hold the same lock, so parallel
// `go test ./...` runs serialize across packages on the shared TEST DB and
// avoid cross-package cleanup races (e.g. DELETE FROM assets WHERE id > X
// from one package deleting assets created by another).
//
// 锁挂在测试库（pojun_test）上，不是服务本体用的库——即使有人直接在真实库
// 上点了什么，也不会被测试套件挡在 advisory lock 外面。
func TestMain(m *testing.M) {
	dsn, err := config.TestDatabaseDSN()
	if err != nil {
		// No DB configured — tests that need PG will skip themselves.
		os.Exit(m.Run())
	}
	// 每次测试运行都从干净的测试库开始：drop + recreate。
	//
	// 为什么必须重建而不是复用：测试之间有大量「统计总数」的断言
	// （builtin agents 数、随包 KB 条目数、profile 顺序等），复用库时上一次
	// 运行留下的行会直接把这些断言打红，看起来像代码坏了。测试库随时可以
	// 毁掉重建，代价只有一次 schema 铺设。
	if err := resetTestDatabase(dsn); err != nil {
		fmt.Fprintf(os.Stderr, "[testmain] 重建测试库失败: %v\n", err)
		os.Exit(1)
	}
	// 测试库可能还不存在：Open 会先 ensureDatabase 建库并 apply schema。
	// 这里先打开一次让它就位，锁才有地方挂。
	if d, err := Open(dsn); err == nil {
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
