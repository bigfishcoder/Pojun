package config

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// 测试库必须是「同一个实例、换库名」：主机/端口/凭据/sslmode 全部保留，
// 只有 database 被换成 pojun_test。这条锁住隔离的核心语义。
func TestTestPostgresDSN_SwapsOnlyDatabaseName(t *testing.T) {
	t.Setenv(TestDSNOverrideEnv, "")
	t.Setenv("POJUN_PG_DSN", "postgres://alice:s3cret@db.local:6543/prod_db?sslmode=require")
	dsn, source, err := TestPostgresDSN()
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("returned dsn unparseable: %v", err)
	}
	if cfg.Database != TestDatabaseName {
		t.Fatalf("database = %q, want %q", cfg.Database, TestDatabaseName)
	}
	if cfg.Host != "db.local" || cfg.Port != 6543 {
		t.Fatalf("host:port = %s:%d, want db.local:6543", cfg.Host, cfg.Port)
	}
	if cfg.User != "alice" || cfg.Password != "s3cret" {
		t.Fatalf("credentials lost: user=%q", cfg.User)
	}
	if source == "" {
		t.Fatal("source 不能为空——启动日志要能说清连的是哪个库")
	}
}

// 显式覆盖（CI 并行跑一次性库）时原样返回。
func TestTestPostgresDSN_OverrideWins(t *testing.T) {
	t.Setenv("POJUN_PG_DSN", "postgres://x@y:1/ignored?sslmode=disable")
	t.Setenv(TestDSNOverrideEnv, "postgres://u:p@h:5/scratch_42?sslmode=disable")
	dsn, _, err := TestPostgresDSN()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database != "scratch_42" {
		t.Fatalf("override ignored: database=%q", cfg.Database)
	}
}

// 主 DSN 不可用时必须回落仓库根的 config.json，而不是直接报「未配置」——
// 否则从各包目录跑 `go test` 会把整套集成测试全 skip 掉。
func TestTestDatabaseDSN_FallsBackToRepoConfig(t *testing.T) {
	t.Setenv("POJUN_PG_DSN", "")
	t.Setenv(TestDSNOverrideEnv, "")
	// 用仓库外层定义的 parseDatabaseDSN 单测回落解析本身；不断言存在 config.json，
	// 因为 CI 上可能没有它（此时允许返回空错误）。
	raw := `{"database":{"host":"127.0.0.1","port":5433,"user":"pojun","password":"pw","dbname":"pojun","sslmode":"disable"}}`
	got := parseDatabaseDSN(raw)
	if got == "" {
		t.Fatal("parseDatabaseDSN 没从 database 字段拼出 DSN")
	}
	cfg, err := pgx.ParseConfig(got)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 5433 || cfg.Database != "pojun" {
		t.Fatalf("parsed wrong: %s:%d/%s", cfg.Host, cfg.Port, cfg.Database)
	}
}
