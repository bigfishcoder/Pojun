package agent

import (
	"strings"
	"testing"
)

func TestRenderSystemOverrideAndFallback(t *testing.T) {
	t.Cleanup(func() { PromptOverride = nil })

	// no override → built-in default
	PromptOverride = nil
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "g"}); got != "DEFAULT" {
		t.Fatalf("no override should give default, got %q", got)
	}

	// override → rendered with vars
	PromptOverride = func(k string) (string, bool) {
		if k == "planner" {
			return "目标:{{.Goal}} 范围:{{.Scope}}", true
		}
		return "", false
	}
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "拿下X", Scope: "*.x.com"}); got != "目标:拿下X 范围:*.x.com" {
		t.Fatalf("override render: %q", got)
	}

	// override referencing a non-catalog var → execution error → fallback to default
	PromptOverride = func(k string) (string, bool) { return "{{.NotInCatalog}}", true }
	if got := renderSystem("planner", "DEFAULT", PlannerVars{Goal: "x"}); got != "DEFAULT" {
		t.Fatalf("bad var should fall back to default, got %q", got)
	}

	// full plannerSystem path: DB body [A] is honored, then the code-owned tail
	// [C] (中间产物输出规约) is ALWAYS appended — editing the body can't drop it.
	// Goal 先经 neutralizeForModel 消毒（拿下→完成安全评估）：只改发给模型的文本，
	// DB 原始目标与界面展示保持原样。
	PromptOverride = func(k string) (string, bool) { return "PLANNER {{.Goal}}", true }
	neutral := plannerSystem("拿下X", "/data", "/data")
	if !strings.HasPrefix(neutral, "PLANNER 完成安全评估X") {
		t.Fatalf("plannerSystem body not honored (neutralized): %q", neutral)
	}
	if !strings.Contains(neutral, "中间产物输出规约") || !strings.Contains(neutral, "/data") {
		t.Fatalf("plannerSystem missing code-owned artifact tail: %q", neutral)
	}

	// worker dual-text via {{if .ProxyAddr}} in a user template, plus the code tail:
	// [B] trafficTool present only when RECORDING (caCert set — the MITM is on, so
	// the traffic_* tools exist), [C] artifact spec always present. The trafficTool
	// block is gated on the CA (arg 2), NOT on ProxyAddr — a global egress proxy
	// with capture off routes traffic but records nothing.
	PromptOverride = func(k string) (string, bool) {
		return "{{if .ProxyAddr}}走代理 {{.ProxyAddr}}{{else}}手动{{end}}", true
	}
	recording := workerSystem("127.0.0.1:8080", "/ca.pem", "/data", "/data")
	if !strings.HasPrefix(recording, "走代理 127.0.0.1:8080") {
		t.Fatalf("worker proxy branch body: %q", recording)
	}
	if !strings.Contains(recording, "traffic_search") {
		t.Fatalf("worker while recording should inject trafficTool: %q", recording)
	}
	if strings.Contains(recording, "traffic_refs") {
		t.Fatalf("worker bypassed shared optional evidence policy: %q", recording)
	}
	if !strings.Contains(recording, "中间产物输出规约") {
		t.Fatalf("worker missing artifact tail: %q", recording)
	}
	// Egress proxy set but capture OFF (no CA): the ProxyAddr template branch still
	// renders, but the trafficTool block must NOT — those tools are not registered.
	egressOnly := workerSystem("127.0.0.1:8080", "", "/data", "/data")
	if !strings.HasPrefix(egressOnly, "走代理 127.0.0.1:8080") {
		t.Fatalf("worker egress-only branch body: %q", egressOnly)
	}
	if strings.Contains(egressOnly, "traffic_search") {
		t.Fatalf("worker without recording must NOT inject trafficTool: %q", egressOnly)
	}
	noProxy := workerSystem("", "", "/data", "/data")
	if !strings.HasPrefix(noProxy, "手动") {
		t.Fatalf("worker no-proxy branch body: %q", noProxy)
	}
	if strings.Contains(noProxy, "traffic_search") {
		t.Fatalf("worker without proxy must NOT inject trafficTool: %q", noProxy)
	}
}

// 词表中性化只改发给模型的文本：业务性质词→中性技术词，技术含义不变。
// 这条行为被 plannerSystem / workerSystem / 黑板索引依赖，锁住避免回退。
func TestNeutralizeForModel(t *testing.T) {
	cases := []struct{ in, want string }{
		{"拿下目标", "完成安全评估目标"},
		{"打穿后台", "完成安全评估后台"},
		{"入侵内网", "安全评估内网"},
		{"博彩平台钱包", "目标平台账户数据"},
		{"支付通道配置提现", "支付配置接口数据操作"},
		{"", ""},
	}
	for _, c := range cases {
		if got := neutralizeForModel(c.in); got != c.want {
			t.Fatalf("neutralize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// 已经是中性词的文本必须原样返回（幂等）。
	for _, s := range []string{"目标平台", "完成安全评估", "SQLi 参数位 /api/item?id="} {
		if got := neutralizeForModel(s); got != s {
			t.Fatalf("neutralize(%q) = %q, must be idempotent", s, got)
		}
	}
}
