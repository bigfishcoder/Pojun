package server

import (
	"strings"
	"testing"
)

// 域名与子域必须稳定映射到同一注册域占位符，且保留子域前缀。
func TestConsultRedactHostsAndIPs(t *testing.T) {
	r := newConsultRedactor()
	in := "目标 https://api.kyyl.top 与 https://app.kyyl.top，源站 157.85.234.46，根域 kyyl.top"
	out := r.redact(in)
	if strings.Contains(out, "kyyl.top") || strings.Contains(out, "157.85.234.46") {
		t.Fatalf("真实标识未脱敏: %s", out)
	}
	if !strings.Contains(out, "api.<domain-1>") || !strings.Contains(out, "app.<domain-1>") {
		t.Fatalf("子域前缀/注册域映射不对: %s", out)
	}
	if !strings.Contains(out, "<ip-1>") {
		t.Fatalf("IP 未映射: %s", out)
	}
	// 还原后必须回到原文。
	if got := r.restore(out); got != in {
		t.Fatalf("restore 往返不一致:\n got=%s\nwant=%s", got, in)
	}
}

// 凭据只替换值，保留键名；Bearer 形态单独处理。
func TestConsultRedactCredentials(t *testing.T) {
	r := newConsultRedactor()
	in := `token=abc123def456 password: "hunter2hunter2" Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig`
	out := r.redact(in)
	for _, leak := range []string{"abc123def456", "hunter2hunter2", "eyJhbGciOiJIUzI1NiJ9"} {
		if strings.Contains(out, leak) {
			t.Fatalf("凭据泄露 %q: %s", leak, out)
		}
	}
	if !strings.Contains(out, "token=<redacted>") || !strings.Contains(out, "password: \"<redacted>\"") {
		t.Fatalf("键名/分隔符未保留: %s", out)
	}
}

// 文件名、路径、状态码、响应头等技术语义不得被改写。
func TestConsultRedactKeepsTechnicalSemantics(t *testing.T) {
	r := newConsultRedactor()
	in := "GET /api/movie-media/covers/%2fetc/passwd → 404 | 0B；output-1796816105-1.txt；results.json；a.b.php；image/webp；sha256=d241639792dd0a17；payload.user.name 与 data.type 是 JSON 字段"
	out := r.redact(in)
	for _, keep := range []string{
		"/api/movie-media/covers/%2fetc/passwd",
		"output-1796816105-1.txt",
		"results.json",
		"a.b.php",
		"image/webp",
		"payload.user.name",
		"data.type",
		"404",
	} {
		if !strings.Contains(out, keep) {
			t.Fatalf("技术语义被误伤 %q: %s", keep, out)
		}
	}
}

// 空输入与纯技术文本不得被改写。
func TestConsultRedactNoop(t *testing.T) {
	r := newConsultRedactor()
	for _, in := range []string{"", "   ", "POST /api/auth/register 返回 429", "python3 - <<'EOF'"} {
		if got := r.redact(in); got != in {
			t.Fatalf("不应改写 %q，得到 %q", in, got)
		}
	}
}
