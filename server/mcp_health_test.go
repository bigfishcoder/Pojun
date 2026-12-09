package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chu0119/pojun/db"
)

func TestRedactMCPError(t *testing.T) {
	m := &db.MCPServer{Env: json.RawMessage(`{"X-API-Key":"supersecretvalue","EMPTY":""}`)}
	raw := errors.New("dial https://alice:p%40ss@mcp.example.com/sse?token=abc123 failed; key=supersecretvalue")
	got := redactMCPError(m, raw)

	for _, leak := range []string{"alice", "p%40ss", "token=abc123", "supersecretvalue"} {
		if strings.Contains(got, leak) {
			t.Errorf("redacted error leaked %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "mcp.example.com") {
		t.Errorf("host should remain for diagnosis: %s", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("error must be single-line: %q", got)
	}
	if len([]rune(got)) > 501 {
		t.Errorf("error too long: %d runes", len([]rune(got)))
	}
}

func TestRedactMCPErrorNilSafe(t *testing.T) {
	if got := redactMCPError(nil, nil); got != "" {
		t.Errorf("nil error should produce empty message: %q", got)
	}
	// 没有 env 也不能 panic。
	if got := redactMCPError(&db.MCPServer{}, errors.New("boom")); got != "boom" {
		t.Errorf("got %q", got)
	}
}

// TestMCPReachabilityHint 保证「连不上」能被翻译成可执行下一步，而不是把
// `connect: connection refused` 原样丢给用户；sse 还要附上传输方式排查提示。
func TestMCPReachabilityHint(t *testing.T) {
	sse := &db.MCPServer{Name: "burp", Transport: "sse", URL: "http://127.0.0.1:9876/sse"}
	got := mcpReachabilityHint(sse, errors.New(`Get "http://127.0.0.1:9876/sse": dial tcp 127.0.0.1:9876: connect: connection refused`))
	if !strings.Contains(got, "没有服务在监听") {
		t.Errorf("本地拒连应明确提示服务未启动: %s", got)
	}
	if !strings.Contains(got, "http") {
		t.Errorf("sse 应提示改用 Streamable HTTP: %s", got)
	}

	// URL 里的查询串（常见于 ?token=）不能原样进提示文案。
	withToken := &db.MCPServer{Name: "burp", Transport: "sse", URL: "http://127.0.0.1:9876/sse?token=supersecret"}
	got = mcpReachabilityHint(withToken, errors.New("dial tcp 127.0.0.1:9876: connect: connection refused"))
	if strings.Contains(got, "supersecret") {
		t.Errorf("提示文案泄露了 URL 查询串: %s", got)
	}

	remote := &db.MCPServer{Name: "x", Transport: "http", URL: "https://mcp.example.com/mcp/"}
	got = mcpReachabilityHint(remote, errors.New("mcp http 401: unauthorized"))
	if !strings.Contains(got, "工具发现失败") {
		t.Errorf("未知错误应落到兜底分支: %s", got)
	}
	if strings.Contains(got, "Streamable HTTP") {
		t.Errorf("非 sse 不应出现传输方式提示: %s", got)
	}
}

func TestMCPHealthTimeoutBound(t *testing.T) {
	// 启动自检不能无限等一个挂死的 stdio MCP；npx 冷启动实测常需 30–90s，
	// 上限放宽到 90s（v0.9.90），超过仍需回到有界超时。
	if mcpHealthCheckTimeout <= 0 || mcpHealthCheckTimeout > 90*time.Second {
		t.Fatalf("mcpHealthCheckTimeout = %v", mcpHealthCheckTimeout)
	}
}

// TestManualDiscoverBypassesFailureCooldown 守住「点刷新/重新添加也连不上」这个
// 回归：一次失败会写 10 分钟冷却，用户把 Burp 的 MCP 监听起来后手动刷新，如果
// 冷却仍然生效就会直接跳过连接，卡片永远停在旧错误上。
func TestManualDiscoverBypassesFailureCooldown(t *testing.T) {
	const name = "test-cooldown-bypass"
	clearMCPFailure(name)
	t.Cleanup(func() { clearMCPFailure(name) })

	markMCPFailed(name, 10*time.Minute)
	if _, bad := mcpFailedUntil(name); !bad {
		t.Fatal("前置：失败冷却未生效")
	}

	// 非手动路径必须保留冷却（agent 每轮都连，不能让坏服务器刷屏）。
	var s *Server
	m := &db.MCPServer{Name: name, Transport: "sse"}
	if err := s.discoverAndCacheMCP(t.Context(), m); err == nil {
		t.Fatal("空 URL 应当连接失败")
	}
	if _, bad := mcpFailedUntil(name); !bad {
		t.Fatal("非手动探测不应清除冷却")
	}

	// 手动路径必须先清冷却再连接，否则修好端点后刷新也无效。
	if err := s.discoverAndCacheMCP(t.Context(), m, true); err == nil {
		t.Fatal("空 URL 应当连接失败")
	}
	if _, bad := mcpFailedUntil(name); bad {
		t.Fatal("手动刷新应绕过并清除失败冷却")
	}
}
