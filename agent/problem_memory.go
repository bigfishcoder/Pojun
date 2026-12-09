package agent

// 问题层战略记忆（v6）：异常账本 / 机制模型 / 根因账本。
//
// 攻击树记「打哪里」，原语记「手里有什么」，证伪账本记「哪里不通」——这三类
// 回答的都是"已知方向上的推进"。剩下的空白是「问题记忆」：
//   - 异常账本：worker 记下的"说不通"观察（record_fact anomaly=true），在被
//     explains 关闭前每轮进 P0，逼 planner 归因或派验证——异常是原创问题的原料。
//   - 机制模型：attack_node 的 surface=mechanism，承载"系统隐含规则"的假设
//     （权限怎么判、状态机怎么转、租户键怎么拼），并派生四类边界探测。
//   - 根因账本：finding 的 root_cause_class（六类设计缺陷），把单个漏洞抽象成
//     一类根因，支撑"同根因跨面"的新方向推导（几何邻近 → 因果邻近）。
//
// 三块都是确定性渲染，不消耗 LLM 调用。

import (
	"fmt"
	"strings"

	"github.com/chu0119/pojun/db"
)

// 根因分类（finding.root_cause_class）：比 root_cause_key 粗一层——
// key 标识"同一个根因实例"，class 标识"同一种设计缺陷"，用于跨面推演。
const (
	RCAInputValidation = "input_validation" // 输入校验缺失（注入/上传/路径/反序列化）
	RCAAuthzModel      = "authz_model"      // 权限模型缺陷（越权/IDOR/未授权）
	RCAStateMachine    = "state_machine"    // 状态机/业务逻辑缺陷（订单/支付/流程绕过）
	RCARace            = "race"             // 竞态/并发缺陷
	RCATrustBoundary   = "trust_boundary"   // 信任边界错误（SSRF/内网互信/代理信任）
	RCAConfig          = "config"           // 配置/部署缺陷（默认口令/暴露面/调试接口）
	RCAOther           = "other"            // 无法归类
)

var rootCauseClassSet = map[string]bool{
	RCAInputValidation: true, RCAAuthzModel: true, RCAStateMachine: true,
	RCARace: true, RCATrustBoundary: true, RCAConfig: true, RCAOther: true,
}

var rootCauseClassLabels = map[string]string{
	RCAInputValidation: "输入校验",
	RCAAuthzModel:      "权限模型",
	RCAStateMachine:    "状态机/业务逻辑",
	RCARace:            "竞态",
	RCATrustBoundary:   "信任边界",
	RCAConfig:          "配置/部署",
	RCAOther:           "未归类",
}

// rootCauseClassAliases 接受中英文与常见变体写法。
var rootCauseClassAliases = map[string]string{
	"input_validation": RCAInputValidation, "input": RCAInputValidation, "validation": RCAInputValidation,
	"输入校验": RCAInputValidation, "注入": RCAInputValidation,
	"authz_model": RCAAuthzModel, "authz": RCAAuthzModel, "authorization": RCAAuthzModel,
	"idor": RCAAuthzModel, "权限": RCAAuthzModel, "越权": RCAAuthzModel,
	"state_machine": RCAStateMachine, "business_logic": RCAStateMachine, "logic": RCAStateMachine,
	"业务逻辑": RCAStateMachine, "状态机": RCAStateMachine,
	"race": RCARace, "race_condition": RCARace, "concurrency": RCARace, "竞态": RCARace, "并发": RCARace,
	"trust_boundary": RCATrustBoundary, "trust": RCATrustBoundary, "ssrf": RCATrustBoundary,
	"信任边界": RCATrustBoundary, "信任": RCATrustBoundary,
	"config": RCAConfig, "misconfig": RCAConfig, "configuration": RCAConfig, "配置": RCAConfig, "部署": RCAConfig,
	"other": RCAOther,
}

// NormalizeRootCauseClass 归一显式给出的根因类；未登记返回空串（调用方决定是否推断）。
func NormalizeRootCauseClass(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" {
		return ""
	}
	if rootCauseClassSet[t] {
		return t
	}
	for _, part := range strings.FieldsFunc(t, func(r rune) bool {
		return r == '/' || r == ',' || r == '|' || r == ' '
	}) {
		if c, ok := rootCauseClassAliases[strings.TrimSpace(part)]; ok {
			return c
		}
	}
	if c, ok := rootCauseClassAliases[t]; ok {
		return c
	}
	return ""
}

// InferRootCauseClass 从漏洞类别/名称/摘要推断根因类（顺序即优先级：竞态与
// 状态机类优先于注入类——"支付改价"首先是业务逻辑缺陷，不是输入校验）。
func InferRootCauseClass(vulnClass, name, summary string) string {
	text := strings.ToLower(vulnClass + " " + name + " " + summary)
	rules := []struct {
		class string
		kws   []string
	}{
		{RCARace, []string{"竞态", "并发", "race", "竞争条件"}},
		{RCAStateMachine, []string{"支付", "订单", "退款", "结算", "流程绕过", "状态机", "业务逻辑", "逻辑缺陷", "任意用户", "改价", "优惠券"}},
		{RCAAuthzModel, []string{"越权", "idor", "未授权", "权限", "访问控制", "authz", "水平", "垂直"}},
		{RCATrustBoundary, []string{"ssrf", "内网", "信任", "元数据", "代理", "dns rebinding", "跨域信任"}},
		{RCAConfig, []string{"配置", "默认口令", "默认密码", "暴露", "actuator", "swagger", "调试", "信息泄露", "目录遍历"}},
		{RCAInputValidation, []string{"注入", "sql", "xss", "上传", "路径", "反序列化", "命令执行", "rce", "xxe", "ssti", "文件包含", "crlf"}},
	}
	for _, r := range rules {
		for _, kw := range r.kws {
			if strings.Contains(text, kw) {
				return r.class
			}
		}
	}
	return RCAOther
}

// RootCauseClassLabel 返回中文短名（渲染用）。
func RootCauseClassLabel(c string) string {
	if s, ok := rootCauseClassLabels[c]; ok {
		return s
	}
	return c
}

// RootCauseClassPromptText 是给 report_finding 工具描述用的类别清单。
func RootCauseClassPromptText() string {
	var parts []string
	for _, c := range []string{RCAInputValidation, RCAAuthzModel, RCAStateMachine, RCARace, RCATrustBoundary, RCAConfig} {
		parts = append(parts, c+"("+RootCauseClassLabel(c)+")")
	}
	return strings.Join(parts, " / ")
}

// ── 异常账本 ───────────────────────────────────────────────────────

// factExplainedIDs 扫 fact 节点的 explains 字段，返回已被解释/关闭的 fact id。
func factExplainedIDs(facts []*db.Node) map[int64]bool {
	out := map[int64]bool{}
	for _, f := range facts {
		if f == nil {
			continue
		}
		pl := decodeNodePayload(f)
		raw, ok := pl["explains"]
		if !ok {
			continue
		}
		for _, id := range anyInt64List(raw) {
			if id > 0 {
				out[id] = true
			}
		}
	}
	return out
}

// unexplainedAnomalies 挑出未解释异常（anomaly=true 且未被任何 fact 的 explains
// 引用），最新在前（入参 facts 已按 id 降序），最多 limit 条。
func unexplainedAnomalies(facts []*db.Node, limit int) []string {
	if limit <= 0 {
		limit = 3
	}
	explained := factExplainedIDs(facts)
	var out []string
	for _, f := range facts {
		if f == nil {
			continue
		}
		pl := decodeNodePayload(f)
		if b, _ := pl["anomaly"].(bool); !b {
			continue
		}
		if explained[f.ID] {
			continue
		}
		line := fmt.Sprintf("#%d %s", f.ID, clipText(textOf(pl["summary"]), 46))
		if c := textOf(pl["confidence"]); c == "inferred" {
			line += "(inferred)"
		}
		out = append(out, line)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// renderAnomalyBrief 从探索图读取异常账本（读失败=空块，不阻断规划）。
func renderAnomalyBrief(t *ToolSet) []string {
	if t == nil || t.ts == nil {
		return nil
	}
	facts, err := t.ts.ListByKind(db.KindFact, 300)
	if err != nil {
		return nil
	}
	return unexplainedAnomalies(facts, 3)
}

// ── 根因账本 ───────────────────────────────────────────────────────

// renderRootCauseBriefFromFindings 按根因类聚合 finding，输出「类×次数」；
// 某类只出现过一次时标「单面,可跨面」——提示同根因跨面尚未验证。
// 显式 root_cause_class 优先；历史数据用类别/名称/摘要推断兜底。
func renderRootCauseBriefFromFindings(nodes []*db.Node) []string {
	if len(nodes) == 0 {
		return nil
	}
	type agg struct {
		class string
		n     int
	}
	counts := map[string]*agg{}
	var order []string
	for _, n := range nodes {
		if n == nil {
			continue
		}
		pl := decodeNodePayload(n)
		class := NormalizeRootCauseClass(textOf(pl["root_cause_class"]))
		if class == "" {
			class = InferRootCauseClass(textOf(pl["vulnclass"]), textOf(pl["name"]), textOf(pl["summary"]))
		}
		if class == "" || class == RCAOther {
			continue
		}
		a := counts[class]
		if a == nil {
			a = &agg{class: class}
			counts[class] = a
			order = append(order, class)
		}
		a.n++
	}
	var out []string
	for i, class := range order {
		if i >= 4 {
			break
		}
		a := counts[class]
		line := fmt.Sprintf("%s×%d", RootCauseClassLabel(class), a.n)
		if a.n <= 1 {
			line += "(单面,可跨面)"
		}
		out = append(out, line)
	}
	return out
}

// renderRootCauseBrief 从探索图读取根因账本。
func renderRootCauseBrief(t *ToolSet) []string {
	if t == nil || t.ts == nil {
		return nil
	}
	nodes, err := t.ts.ListByKind(db.KindFinding, 500)
	if err != nil {
		return nil
	}
	return renderRootCauseBriefFromFindings(nodes)
}

// anyInt64List 把 payload 里数组（JSON 数字/字符串）归一成 id 列表。
func anyInt64List(v any) []int64 {
	switch xs := v.(type) {
	case []any:
		out := make([]int64, 0, len(xs))
		for _, x := range xs {
			switch n := x.(type) {
			case float64:
				out = append(out, int64(n))
			case int64:
				out = append(out, n)
			case int:
				out = append(out, int64(n))
			case string:
				var id int64
				if _, err := fmt.Sscanf(n, "%d", &id); err == nil {
					out = append(out, id)
				}
			}
		}
		return out
	case []int64:
		return xs
	case []string:
		out := make([]int64, 0, len(xs))
		for _, s := range xs {
			var id int64
			if _, err := fmt.Sscanf(s, "%d", &id); err == nil {
				out = append(out, id)
			}
		}
		return out
	}
	return nil
}
