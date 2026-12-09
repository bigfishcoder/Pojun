package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPostgresDSNPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	os.WriteFile(cfgPath, []byte(`{"database":{"host":"10.1.2.3","port":6000,"user":"u","password":"p","dbname":"d","sslmode":"require"}}`), 0o644)
	t.Setenv("POJUN_CONFIG", cfgPath)

	// no env DSN → built from config file fields
	t.Setenv("POJUN_PG_DSN", "")
	got, _, err := PostgresDSN()
	want := "postgres://u:p@10.1.2.3:6000/d?sslmode=require"
	if err != nil || got != want {
		t.Fatalf("from file: got %q err %v want %q", got, err, want)
	}

	// env wins over config file
	t.Setenv("POJUN_PG_DSN", "postgres://envwins/x")
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://envwins/x" {
		t.Fatalf("env should win, got %q err %v", got, err)
	}

	// no env, no file → error (no built-in default)
	t.Setenv("POJUN_PG_DSN", "")
	t.Setenv("POJUN_CONFIG", filepath.Join(dir, "nope.json"))
	if got, _, err := PostgresDSN(); err == nil {
		t.Fatalf("missing config should error, got %q", got)
	}

	// full dsn in config file is used verbatim
	os.WriteFile(cfgPath, []byte(`{"database":{"dsn":"postgres://full/dsn"}}`), 0o644)
	t.Setenv("POJUN_CONFIG", cfgPath)
	if got, _, err := PostgresDSN(); err != nil || got != "postgres://full/dsn" {
		t.Fatalf("file dsn verbatim, got %q err %v", got, err)
	}
}

// TestOASTEnvOverlay 钉住「镜像内没有 config.json 时靠环境变量开启 OAST」这条
// 路径：容器部署只注入环境变量，缺了覆盖 oast_token 会一直报未启用。
func TestOASTEnvOverlay(t *testing.T) {
	// 文件不存在（容器形态）：仍需读环境变量
	t.Setenv("POJUN_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("POJUN_OAST_ENABLED", "1")
	t.Setenv("POJUN_OAST_LISTEN_ADDR", "127.0.0.1:16599")
	t.Setenv("POJUN_OAST_EXTERNAL_BASE", "https://oast.example.com")
	t.Setenv("POJUN_OAST_ZONE", "oast.example.com")
	c := Load()
	if !c.OAST.Enabled || c.OAST.ListenAddr != "127.0.0.1:16599" ||
		c.OAST.ExternalBase != "https://oast.example.com" || c.OAST.Zone != "oast.example.com" {
		t.Fatalf("env overlay not applied: %+v", c.OAST)
	}

	// 配置文件给了值，env 覆盖它
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	os.WriteFile(cfgPath, []byte(`{"oast":{"enabled":false,"listen_addr":"127.0.0.1:1111"}}`), 0o644)
	t.Setenv("POJUN_CONFIG", cfgPath)
	c = Load()
	if !c.OAST.Enabled || c.OAST.ListenAddr != "127.0.0.1:16599" {
		t.Fatalf("env should win over file, got %+v", c.OAST)
	}

	// 显式关闭
	t.Setenv("POJUN_OAST_ENABLED", "off")
	if c = Load(); c.OAST.Enabled {
		t.Fatalf("POJUN_OAST_ENABLED=off should disable, got %+v", c.OAST)
	}
}
