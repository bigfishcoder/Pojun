package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chu0119/pojun/db"
)

func TestBlackhatROIAndPriority(t *testing.T) {
	// 高影响高概率低成本的 ROI 必须显著高于低影响低概率高成本。
	hi := IntentROI(9, 8, 2, 2)
	lo := IntentROI(2, 2, 8, 8)
	if hi <= lo {
		t.Fatalf("ROI 单调性失效：hi=%v lo=%v", hi, lo)
	}
	// 边界：全 0 输入不得出现 NaN 或负值。
	if v := IntentROI(0, 0, 0, 0); v < 0 || v > 10 {
		t.Fatalf("ROI 越界：%v", v)
	}
	// 相同 ROI，crown 的优先级必须不低于 outer。
	roi := 7.0
	if EffectivePriority(roi, TierCrown) < EffectivePriority(roi, TierOuter) {
		t.Fatal("tier 权重未生效：crown 优先级低于 outer")
	}
	// 优先级必须落在 1–10。
	for _, roi := range []float64{-1, 0, 3.2, 9.9, 12} {
		for _, tier := range []string{TierCrown, TierCore, TierOuter, ""} {
			p := EffectivePriority(roi, tier)
			if p < 1 || p > 10 {
				t.Fatalf("priority 越界：roi=%v tier=%q → %d", roi, tier, p)
			}
		}
	}
}

func TestBlackhatNormalizers(t *testing.T) {
	if NormalizeTier("CROWN") != TierCrown {
		t.Fatal("tier 大小写归一失败")
	}
	if NormalizeTier("") != TierOuter {
		t.Fatal("空 tier 应回落 outer（宁可低估）")
	}
	if NormalizePrimitiveType(" cred ") != PrimCred {
		t.Fatal("原语类型归一失败")
	}
	if NormalizePrimitiveType("maybe_rce") != "" {
		t.Fatal("未登记的原语类型必须被拒绝")
	}
}

func TestBlackhatClassifyBlocker(t *testing.T) {
	cases := []struct {
		name string
		ev   BlockerEvidence
		want string
	}{
		{"dns", BlockerEvidence{ErrText: "dial tcp: lookup target.local: no such host"}, BlockDNS},
		{"tls", BlockerEvidence{ErrText: "read tcp: connection reset by peer"}, BlockTLSNet},
		{"rate", BlockerEvidence{Status: 429}, BlockRate},
		{"auth", BlockerEvidence{Status: 401}, BlockAuth},
		{"input", BlockerEvidence{Status: 422}, BlockInput},
		{"waf-body", BlockerEvidence{Status: 403, Body: "Attention Required! Cloudflare"}, BlockWAF},
		{"waf-plain", BlockerEvidence{Status: 403}, BlockWAF},
		{"auth-403-json", BlockerEvidence{Status: 403, Body: `{"error":"unauthorized"}`}, BlockAuth},
		{"soft200", BlockerEvidence{Status: 200, Body: "request blocked by waf"}, BlockHoney},
		{"none", BlockerEvidence{Status: 200, Body: "ok"}, ""},
	}
	for _, c := range cases {
		got, _ := ClassifyBlocker(c.ev)
		if got != c.want {
			t.Fatalf("%s: 期望 %q，得到 %q", c.name, c.want, got)
		}
	}
	// 每一类根因都必须有可执行的绕过菜单——空菜单等于让模型自己瞎猜。
	for _, cls := range []string{BlockDNS, BlockTLSNet, BlockWAF, BlockRate, BlockAuth, BlockInput, BlockHoney} {
		if len(BypassMenu(cls)) == 0 {
			t.Fatalf("%s 缺少绕过菜单", cls)
		}
	}
}

func TestBlackhatArchetypes(t *testing.T) {
	got := DetectArchetypes([]string{"Spring Boot", "Shiro"}, []int{8080}, []string{"https://x/api/"})
	found := map[string]bool{}
	for _, a := range got {
		found[a] = true
	}
	if !found[ArchJavaLegacy] {
		t.Fatalf("Java 企业栈未识别：%v", got)
	}
	if !found[ArchSPAAPI] {
		t.Fatalf("SPA/API 画像未识别（/api/ 特征）：%v", got)
	}
	// 每个画像都要有可执行的打法建议。
	for _, a := range archetypeOrder {
		if ArchetypePlaybook(a) == "" {
			t.Fatalf("%s 缺少打法建议", a)
		}
	}
	if len(DetectArchetypes(nil, nil, nil)) != 0 {
		t.Fatal("空输入不应产出画像")
	}
}

func TestBlackhatScanAmmo(t *testing.T) {
	text := "发现 AKIAABCDEFGHIJKLMNOP 与内网 10.1.2.0/24，配置文件里 password: hunter2，另有 /etc/passwd 可读"
	got := ScanAmmo(text)
	want := map[string]bool{PrimToken: true, PrimInternalNet: true, PrimCred: true, PrimLFI: true}
	seen := map[string]bool{}
	for _, k := range got {
		seen[k] = true
	}
	for k := range want {
		if !seen[k] {
			t.Fatalf("弹药识别漏掉 %s：%v", k, got)
		}
	}
	if len(ScanAmmo("普通文本，没有任何弹药")) != 0 {
		t.Fatal("干净文本不应产出弹药")
	}
}

func TestBlackhatEscalationClock(t *testing.T) {
	if stage, _ := EscalationStage(5 * time.Minute); stage != "" {
		t.Fatalf("5 分钟不该触发阶梯，得到 %q", stage)
	}
	if stage, _ := EscalationStage(12 * time.Minute); stage != "nudge" {
		t.Fatalf("12 分钟应为 nudge，得到 %q", stage)
	}
	if stage, _ := EscalationStage(22 * time.Minute); stage != "switch" {
		t.Fatalf("22 分钟应为 switch，得到 %q", stage)
	}
	if stage, _ := EscalationStage(35 * time.Minute); stage != "split" {
		t.Fatalf("35 分钟应为 split，得到 %q", stage)
	}
	if stage, _ := EscalationStage(50 * time.Minute); stage != "park" {
		t.Fatalf("50 分钟应为 park，得到 %q", stage)
	}
}

func TestBlackhatRefutedKey(t *testing.T) {
	if RefutedKey(12, "Injection") != RefutedKey(12, "injection") {
		t.Fatal("证伪键必须大小写不敏感")
	}
	if RefutedKey(12, "injection") == RefutedKey(13, "injection") {
		t.Fatal("不同资产必须是不同键")
	}
}

func TestBlackhatPrereqSatisfiedBy(t *testing.T) {
	avail := map[string]bool{PrimCred: true, PrimInternalNet: true}
	if got := prereqSatisfiedBy("缺管理员口令", avail); got != PrimitiveLabel(PrimCred) {
		t.Fatalf("凭据前置未识别，得到 %q", got)
	}
	if got := prereqSatisfiedBy("缺内网路由", avail); got != PrimitiveLabel(PrimInternalNet) {
		t.Fatalf("内网前置未识别，得到 %q", got)
	}
	if got := prereqSatisfiedBy("缺一个 0day", avail); got != "" {
		t.Fatalf("无法匹配的前置不该误报，得到 %q", got)
	}
	if got := prereqSatisfiedBy("缺管理员口令", nil); got != "" {
		t.Fatal("空原语池不该给出可重开提示")
	}
}

// 作战块的预算分级：P0（跳板/阻断/阶梯）必须无条件进 Index——它是"下一步该干什么"
// 的直接答案；P1（画像/攻击树/弹药/链/拓扑/证伪）只在预算宽松时展开。
func TestBlackboardWarBlocksPrecedence(t *testing.T) {
	data := map[string]any{
		"war_p0": "阻断: #7 waf_block(403/cloudflare) → 查真实源站 IP\n",
		"war_p1": "画像: 传统 Java 企业栈 ▸ 先摸 Actuator/Druid 泄露\n",
	}
	tight := buildBlackboardIndex(data, 56, false)
	if !strings.Contains(tight, "waf_block") {
		t.Fatal("P0 作战块必须无条件进 Index")
	}
	if strings.Contains(tight, "传统 Java") {
		t.Fatal("预算紧张时 P1 不应展开")
	}
	full := buildBlackboardIndex(data, 56, true)
	if !strings.Contains(full, "传统 Java") {
		t.Fatal("预算宽松时 P1 应展开")
	}
}

// 快照渲染的 P0/P1 分段必须不重叠：P0 不携带 P1 的内容，反之亦然。
// 链块（原语组合）已提到 P0——它是「两个 Low 拼成一条 High」的确定性建议，
// 与跳板/阻断同级，放在 P1 会被 56 字符截到只剩一条。
func TestWarSituationRenderSplit(t *testing.T) {
	w := &warSituation{
		Footholds: []string{"立足点#3 10.0.1.5"},
		Chains:    []string{"[逆向直打] #9 用还原签名打隐藏接口"},
	}
	p0 := w.renderP0(56)
	p1 := w.renderP1(56)
	if !strings.Contains(p0, "跳板") {
		t.Fatal("P0 应含跳板块")
	}
	if !strings.Contains(p0, "逆向直打") {
		t.Fatal("P0 应含原语链（链块已提到 P0）")
	}
	if strings.Contains(p1, "逆向直打") {
		t.Fatal("P1 不应重复携带原语链")
	}
	if (&warSituation{}).hasContent() {
		t.Fatal("空快照不该有内容")
	}
}

// warNode 构造一个带 payload 的探索节点（渲染类函数的单测夹具）。
func warNode(id int64, kind, state string, payload map[string]any) *db.Node {
	raw, _ := json.Marshal(payload)
	return &db.Node{ID: id, Kind: kind, State: state, Payload: raw}
}

// 攻击树渲染：计数、ROI 排序、parked 缺口 + 原语命中后的"可重开"标记。
func TestRenderAttackTreeBrief(t *testing.T) {
	tree := []*db.Node{
		warNode(1, db.KindAttackNode, db.StateAttackActive, map[string]any{
			"title": "打穿管理面", "tier": "crown", "roi": 9.0,
		}),
		warNode(2, db.KindAttackNode, db.StateAttackParked, map[string]any{
			"title": "进内网", "tier": "core", "roi": 6.0, "missing_prereq": "缺一个管理员口令",
		}),
		warNode(3, db.KindAttackNode, db.StateAttackAchieved, map[string]any{
			"title": "拿到上传点", "tier": "outer", "roi": 3.0,
		}),
	}
	// 没有原语时：parked 只显示缺口，不给"可重开"。
	noPrim := renderAttackTreeBrief(tree, nil)
	joined := strings.Join(noPrim, " | ")
	if !strings.Contains(joined, "active1") || !strings.Contains(joined, "parked1") {
		t.Fatalf("计数缺失：%v", noPrim)
	}
	if strings.Contains(joined, "可重开") {
		t.Fatal("没有原语时不该提示可重开")
	}
	// 有凭据原语时：parked 的"缺口令"被命中 → 标可重开。
	prim := []*db.Node{
		warNode(10, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{
			"ptype": PrimCred, "summary": "admin:Passw0rd",
		}),
	}
	withPrim := strings.Join(renderAttackTreeBrief(tree, prim), " | ")
	if !strings.Contains(withPrim, "可重开") {
		t.Fatalf("有凭据原语时 parked 应提示可重开：%v", withPrim)
	}
	// ROI 高的 active 节点应排在前面。
	if i, j := strings.Index(withPrim, "打穿管理面"), strings.Index(withPrim, "进内网"); i < 0 || j < 0 || i > j {
		t.Fatalf("ROI 排序失效：%v", withPrim)
	}
}

// 弹药池：只列未消费原语，凭据优先于信息泄露。
func TestRenderAmmunitionBrief(t *testing.T) {
	nodes := []*db.Node{
		warNode(1, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimInfoLeak, "summary": "泄露路径"}),
		warNode(2, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimCred, "summary": "admin:Passw0rd"}),
		warNode(3, db.KindPrimitive, db.StatePrimitiveConsumed, map[string]any{"ptype": PrimToken, "summary": "已用过的令牌"}),
	}
	out := renderAmmunitionBrief(nodes)
	if len(out) != 2 {
		t.Fatalf("应只列 2 条可用原语，得到 %v", out)
	}
	if !strings.Contains(out[0], "凭据") {
		t.Fatalf("凭据应排第一：%v", out)
	}
	for _, l := range out {
		if strings.Contains(l, "已用过的令牌") {
			t.Fatal("已消费原语不该出现在弹药池")
		}
	}
}

// 原语链合成：LFI + 凭据 + 二阶入口各自产出可执行建议。
func TestSynthesizeChainBrief(t *testing.T) {
	prims := []*db.Node{
		warNode(1, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimLFI, "summary": "读文件"}),
		warNode(2, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimStoredSink, "summary": "工单入口"}),
		warNode(3, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimOASTCallback, "summary": "回调 token"}),
		warNode(4, db.KindPrimitive, db.StatePrimitiveAvailable, map[string]any{"ptype": PrimReverseSpec, "summary": "签名算法", "spec": "/api/x"}),
	}
	out := strings.Join(synthesizeChainBrief(prims), " | ")
	for _, want := range []string{"逆向直打", "二阶盲打", "读配置"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少链条建议 %q：%v", want, out)
		}
	}
	if len(synthesizeChainBrief(nil)) != 0 {
		t.Fatal("空原语池不该产出链条")
	}
}

// 阻断渲染：取 forensic 根因并附第一条绕过建议；无 forensic 的记录被忽略。
func TestRenderBlockerBriefAndRefuted(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{
		"blocker_class":     BlockWAF,
		"blocker_signature": "403/cloudflare",
	})
	rs := []db.IntentReflection{
		{IntentID: 7, Dimension: "injection", Payload: payload, AssetIDs: []int64{3}},
		{IntentID: 8, Dimension: "authz", Payload: json.RawMessage(`{"summary":"x"}`)},
	}
	blockers := strings.Join(renderBlockerBrief(rs), " | ")
	// 绕过菜单第一条会被 clipText 截断到 34 字符，取稳定子串 "DNS" 断言（waf_block 的首条建议是查历史 DNS）。
	if !strings.Contains(blockers, BlockWAF) || !strings.Contains(blockers, "DNS") {
		t.Fatalf("阻断块应含根因与绕过建议：%v", blockers)
	}
	refuted := strings.Join(renderRefutedBrief(rs), " | ")
	if !strings.Contains(refuted, "a3×injection") {
		t.Fatalf("证伪账本应含 a3×injection：%v", refuted)
	}
	if len(renderBlockerBrief(nil)) != 0 || len(renderRefutedBrief(nil)) != 0 {
		t.Fatal("空输入不该产出任何行")
	}
}

func TestContainsStage(t *testing.T) {
	lines := []string{"#3 switch(22m) 换角度", "#9 park(50m) 停车"}
	if !containsStage(lines, "park") {
		t.Fatal("应识别 park 档")
	}
	if containsStage(lines, "nudge") {
		t.Fatal("不该误报 nudge 档")
	}
}
