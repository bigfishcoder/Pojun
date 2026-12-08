package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// tls_san 必须能从 TLS 握手拿到证书 SAN（httptest 的自签证书 SAN 含 example.com）。
func TestTLSSANExtractsSAN(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)

	ts := NewToolSet(nil, "test")
	tool := ts.tlsSAN()
	in, _ := json.Marshal(map[string]any{"host": host, "port": port})
	res, err := tool.Call(context.Background(), in, nil)
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	text := res.Flatten()
	if res.IsError {
		t.Fatalf("工具返回错误: %s", text)
	}
	if !strings.Contains(text, "dns_names") || !strings.Contains(text, "example.com") {
		t.Fatalf("结果应含证书 SAN（example.com）: %s", text)
	}
}

// 空 host 必须被拒绝，不能发起请求。
func TestTLSSANRejectsEmptyHost(t *testing.T) {
	ts := NewToolSet(nil, "test")
	tool := ts.tlsSAN()
	in, _ := json.Marshal(map[string]any{"host": "  "})
	res, err := tool.Call(context.Background(), in, nil)
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if !res.IsError {
		t.Fatalf("空 host 应返回错误，实际: %s", res.Flatten())
	}
}
