package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
)

// 测试专用数据库隔离。
//
// 为什么要有这一层：所有依赖 PostgreSQL 的测试（db / server / agent / vault /
// evidence / llmrec / eval / c2 / vulnintel）原先都直接读 POJUN_PG_DSN，而那个
// 连接串指向服务本体正在用的库。跑一次 `go test ./...` 就往真实库里写测试任务、
// 删资产、改配置——「测试数据污染本地数据库」就是这么来的。
//
// 现在测试统一走 TestDatabaseDSN()：同一个 PG 实例（同样的主机/端口/凭据），只把
// 库名换成 pojun_test。服务本体继续用原库，两条写入流物理隔离。
//
// 需要一次性跑在某次性的临时库上（比如 CI 并行）时，用 POJUN_TEST_PG_DSN 整串覆盖。

// TestDatabaseName 是测试专用的库名。要换名字改这里一处即可。
const TestDatabaseName = "pojun_test"

// TestDSNOverrideEnv 是一整串覆盖测试库连接串的环境变量。
const TestDSNOverrideEnv = "POJUN_TEST_PG_DSN"

// TestPostgresDSN 返回指向测试库的连接串。
//
// 库名的替换在解析层用 pgx.ParseConfig 完成，而不是字符串拼接——DSN 可能是
// postgres://user:pass@host:port/db?sslmode=disable 这种带查询参数的 URL，
// 也可能是 key=value 形式，拼字符串两种都会错。
//
// 解析失败时退回原 DSN 并在结果里留下提示：宁可连到真实库也不能把整个测试套件
// 变成一片 skip，真正的错误交给 Ping 报出来。
func TestPostgresDSN() (dsn, source string, err error) {
	if v := strings.TrimSpace(os.Getenv(TestDSNOverrideEnv)); v != "" {
		return v, "环境变量 " + TestDSNOverrideEnv, nil
	}
	base, src, err := testBaseDSN()
	if err != nil {
		return "", "", err
	}
	cfg, perr := pgx.ParseConfig(base)
	if perr != nil || cfg.Database == "" {
		// 解析失败就没有安全边界可言：这里必须报错，不能退回原库——上层 TestMain
		// 会 DROP 连接串里的库，退回去等于清空服务本体数据。
		return "", src, fmt.Errorf("无法从 DSN 解析库名，拒绝用于测试: %v", perr)
	}
	// 安全闸：测试绝不允许落到非测试库上。
	//
	// 真正危险的不是「连错库」而是「重置库」——db/server 的 TestMain 会 DROP 再建
	// 连接串里的那个库。如果 TestDatabaseDSN 因为解析失败悄悄退回原库，那条 DROP
	// 就会打到服务本体正在用的数据上。所以这里一旦发现换成测试库失败，直接报错，
	// 让测试跳过而不是带着生产 DSN 继续跑。
	if cfg.Database == TestDatabaseName || strings.HasPrefix(cfg.Database, TestDatabaseName+"_") {
		return base, src, fmt.Errorf("测试 DSN 已指向 %q，拒绝重复套测试库名（防止嵌套替换）", cfg.Database)
	}
	return forceDatabase(base, TestDatabaseName), src + " → 测试库 " + TestDatabaseName, nil
}

// forceDatabase 把连接串的库名改掉，其余原样保留。
//
// 不能只改 pgx.ParseConfig 再取 ConnString：pgx 的 ConnString 会优先回显
// 解析时缓存的那几个字段，某些输入（带 sslmode=require / 多 host）下 database
// 会被还原成原值。这里对「URL 形式」直接改 Path，「key=value 形式」则追加
// dbname= 覆盖后者（pgx 按后出现的为准）。
func forceDatabase(dsn, dbName string) string {
	if strings.HasPrefix(strings.TrimSpace(dsn), "postgres://") ||
		strings.HasPrefix(strings.TrimSpace(dsn), "postgresql://") {
		schemeEnd := strings.Index(dsn, "://") + 3
		rest := dsn[schemeEnd:]
		// 路径从第一个 '/' 开始；host:port 里不会有 '/'。
		slash := strings.Index(rest, "/")
		if slash < 0 {
			return dsn + "/" + dbName
		}
		query := ""
		if q := strings.Index(rest[slash:], "?"); q >= 0 {
			query = rest[slash+q:]
		}
		return dsn[:schemeEnd] + rest[:slash] + "/" + dbName + query
	}
	// key=value 形式：dbname 放最后即覆盖前面的。
	return dsn + " dbname=" + dbName
}

// TestDatabaseDSN 是无参版本，供各测试包的辅助函数直接调用。
func TestDatabaseDSN() (string, error) {
	dsn, _, err := TestPostgresDSN()
	return dsn, err
}

// testBaseDSN 解析「服务本体用的那个 DSN」：
//
//	env POJUN_PG_DSN  >  D:\pojun\config.json 里 127.0.0.1:5433 的那坨
//
// 注意这里**故意回落到仓库根的 config.json**：`go test` 的工作目录是各个包，
// 而 config.Path() 只找 CWD 和可执行文件旁边，于是 db/ 下跑测试时常拿到
// 「未找到数据库配置」——测试全被 skip，等于没测。为了「测试开箱即跑」，
// 这里额外往上找仓库根的 config.json。这一步只影响测试，服务启动路径不变。
func testBaseDSN() (dsn, source string, err error) {
	if d, s, e := PostgresDSN(); e == nil {
		// 注意：PostgresDSN 会先看 POJUN_PG_DSN。如果那个变量已经被设成测试库
		// （例如有人 export 了），原样返回，由 TestPostgresDSN 的重复套名闸拦截。
		return d, s, nil
	}
	// 向上找最近的 config.json（仓库根），用它的 database 字段拼 DSN。
	dir, _ := os.Getwd()
	for i := 0; i < 5 && dir != ""; i++ {
		p := filepath.Join(dir, "config.json")
		if st, e := os.Stat(p); e == nil && !st.IsDir() {
			if raw, e := os.ReadFile(p); e == nil {
				if d := parseDatabaseDSN(string(raw)); d != "" {
					return d, "仓库 " + p + " (database 字段)", nil
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", "", fmt.Errorf("未找到数据库配置：环境变量 POJUN_PG_DSN 未设置，且配置文件中未提供 database")
}

// parseDatabaseDSN 从 config.json 文本里取出 database 段并拼成 DSN。
// 走正规 JSON 解析而不是正则，避免字段顺序/转义问题。
func parseDatabaseDSN(raw string) string {
	var cfg struct {
		Database struct {
			DSN      string `json:"dsn"`
			Host     string `json:"host"`
			Port     int    `json:"port"`
			User     string `json:"user"`
			Password string `json:"password"`
			DBName   string `json:"dbname"`
			SSLMode  string `json:"sslmode"`
		} `json:"database"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return ""
	}
	d := cfg.Database
	if strings.TrimSpace(d.DSN) != "" {
		return strings.TrimSpace(d.DSN)
	}
	if d.Host == "" || d.DBName == "" {
		return ""
	}
	port := d.Port
	if port == 0 {
		port = 5432
	}
	sslmode := d.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	// 复用 config.go 里 buildDSN 的同一套构造逻辑（密码转义、IPv6 host 加括号），
	// 手拼字符串在密码含 @ / : 或 host 是 IPv6 时都会坏。
	return Database{
		Host: d.Host, Port: port, User: d.User, Password: d.Password,
		DBName: d.DBName, SSLMode: sslmode,
	}.buildDSN()
}
