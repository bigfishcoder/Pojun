package agent

import (
	"strings"
	"testing"

	"github.com/chu0119/pojun/db"
)

// 根因类归一：标准值、别名、中文、非法值。
func TestNormalizeRootCauseClass(t *testing.T) {
	cases := map[string]string{
		"authz_model":      RCAAuthzModel,
		"authz":            RCAAuthzModel,
		"越权":               RCAAuthzModel,
		"RACE_CONDITION":   RCARace,
		"state_machine":    RCAStateMachine,
		"业务逻辑":             RCAStateMachine,
		"信任边界":             RCATrustBoundary,
		"input/validation": RCAInputValidation,
		"not-a-class":      "",
		"":                 "",
	}
	for in, want := range cases {
		if got := NormalizeRootCauseClass(in); got != want {
			t.Fatalf("NormalizeRootCauseClass(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// 根因推断：状态机/权限优先于注入，SSRF 归信任边界，未知归 other。
func TestInferRootCauseClass(t *testing.T) {
	cases := []struct {
		vulnClass, name, summary, want string
	}{
		{"逻辑缺陷", "订单改价", "", RCAStateMachine},
		{"越权", "普通用户访问管理接口", "", RCAAuthzModel},
		{"SSRF", "图片代理读取元数据", "", RCATrustBoundary},
		{"SQL注入", "", "", RCAInputValidation},
		{"竞态", "并发提现", "", RCARace},
		{"其他", "某某现象", "", RCAOther},
	}
	for _, c := range cases {
		if got := InferRootCauseClass(c.vulnClass, c.name, c.summary); got != c.want {
			t.Fatalf("InferRootCauseClass(%q,%q)=%q，期望 %q", c.vulnClass, c.name, got, c.want)
		}
	}
}

// 异常账本：anomaly=true 且未被 explains 引用的才展示；已被解释的消失。
func TestUnexplainedAnomalies(t *testing.T) {
	facts := []*db.Node{
		warNode(3, db.KindFact, "confirmed", map[string]any{
			"summary": "验证完成：响应头差异来自 CDN 缓存", "explains": []any{float64(1)},
		}),
		warNode(2, db.KindFact, "confirmed", map[string]any{
			"summary": "响应头只在 /api 路径出现", "anomaly": true, "confidence": "observed",
		}),
		warNode(1, db.KindFact, "confirmed", map[string]any{
			"summary": "已被解释的异常", "anomaly": true,
		}),
	}
	out := unexplainedAnomalies(facts, 3)
	if len(out) != 1 {
		t.Fatalf("未解释异常应只剩 1 条，实际 %d 条：%v", len(out), out)
	}
	if !strings.Contains(out[0], "#2") || !strings.Contains(out[0], "响应头只在") {
		t.Fatalf("异常行内容不对：%q", out[0])
	}
	if strings.Contains(strings.Join(out, " "), "#1") {
		t.Fatal("被 explains 关闭的异常 #1 不应再出现")
	}
}

// 根因账本：按类聚合、单面提示；未归类不计入。
func TestRootCauseBrief(t *testing.T) {
	nodes := []*db.Node{
		warNode(5, db.KindFinding, "confirmed", map[string]any{
			"summary": "订单改价", "vulnclass": "逻辑缺陷", "root_cause_class": RCAAuthzModel,
		}),
		warNode(4, db.KindFinding, "confirmed", map[string]any{
			"summary": "越权读", "root_cause_class": "authz",
		}),
		warNode(3, db.KindFinding, "confirmed", map[string]any{
			"summary": "SQL 注入", "root_cause_class": RCAInputValidation,
		}),
		warNode(2, db.KindFinding, "confirmed", map[string]any{
			"summary": "没法归类", "root_cause_class": RCAOther,
		}),
	}
	out := renderRootCauseBriefFromFindings(nodes)
	joined := strings.Join(out, " | ")
	if !strings.Contains(joined, "权限模型×2") {
		t.Fatalf("权限模型应聚合为 2，实际：%s", joined)
	}
	if !strings.Contains(joined, "输入校验×1(单面,可跨面)") {
		t.Fatalf("单面根因应带跨面提示，实际：%s", joined)
	}
	if strings.Contains(joined, "未归类") {
		t.Fatalf("未归类不应进入根因账本，实际：%s", joined)
	}
}

// 问题层块的分段：异常进 P0（不可裁剪），根因进 P1。
func TestWarSituationProblemBlocks(t *testing.T) {
	w := &warSituation{
		Anomalies:  []string{"#2 响应头只在 /api 出现"},
		RootCauses: []string{"权限模型×2"},
	}
	p0 := w.renderP0(80)
	p1 := w.renderP1(56)
	if !strings.Contains(p0, "异常:") || !strings.Contains(p0, "#2") {
		t.Fatalf("P0 应含异常块，实际：%s", p0)
	}
	if strings.Contains(p1, "异常:") {
		t.Fatal("P1 不应重复携带异常块")
	}
	if !strings.Contains(p1, "根因:") || !strings.Contains(p1, "权限模型×2") {
		t.Fatalf("P1 应含根因块，实际：%s", p1)
	}
	if !w.hasContent() {
		t.Fatal("只有问题层内容时快照也应非空")
	}
}

// 机制节点在攻击树摘要里带 [机制] 标记。
func TestRenderAttackTreeMechanismMark(t *testing.T) {
	nodes := []*db.Node{
		warNode(7, db.KindAttackNode, db.StateAttackActive, map[string]any{
			"title": "订单归属判定只验 token", "tier": "crown", "surface": "mechanism", "roi": 8.0,
		}),
	}
	out := renderAttackTreeBrief(nodes, nil)
	joined := strings.Join(out, " | ")
	if !strings.Contains(joined, "[机制]") {
		t.Fatalf("机制节点应带 [机制] 标记，实际：%s", joined)
	}
}
