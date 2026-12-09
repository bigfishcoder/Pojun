package agent

// 作战态势快照（v5）：每轮唤醒前把「高级黑帽指挥官该一眼看到的」算好、压好、
// 置顶塞进黑板 Index。
//
// 八个块（按优先级排列，预算吃紧时从后往前截断）：
//
//	跳板   footholds      已拿到的 WebShell/C2/持久化/立足原语
//	链     chains        可立即组合的多跳杀链建议（P0：两个 Low 拼成一条 High）
//	阻断   blockers      法医级失败根因 + 架构级绕过菜单
//	阶梯   escalations   在跑方向的时间阶梯（纠偏/换角度/拆链/停车）
//	画像   archetype      目标技术栈 → 该用哪套战法
//	树     attack_tree    攻击树各态计数 + 活跃节点与 ROI 排行
//	弹药   ammunition    未消费的凭据/令牌/内网/逆向规范
//	证伪   refuted       已证伪的 (资产×维度)，无新证据不许重试
//
// 所有内容都是确定性计算，不消耗 LLM 调用；模型醒来第一屏就是这些东西。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chu0119/pojun/db"
)

// warSituation 是一次作战态势快照。
type warSituation struct {
	Archetypes  []string
	Footholds   []string
	Tree        []string
	Ammo        []string
	Chains      []string
	Blockers    []string
	Escalations []string
	Refuted     []string
	Topology    []string
	// 问题层（v6）：异常账本（未解释的矛盾）与根因账本（设计缺陷分布）。
	// 这两块回答的不是"打哪里/有什么/哪里不通"，而是"哪里说不通/这类问题
	// 还在哪些面上有投影"——原创问题与新方向的原料。
	Anomalies  []string
	RootCauses []string
	// 方法层（v6.1）：可迁移的技术手法（适用条件 + 步骤 + 成功信号）。
	Techniques []string
}

// hasContent 判断快照是否为空（空则整块不渲染，省字节）。
func (w *warSituation) hasContent() bool {
	if w == nil {
		return false
	}
	return len(w.Archetypes)+len(w.Footholds)+len(w.Tree)+len(w.Ammo)+
		len(w.Chains)+len(w.Blockers)+len(w.Escalations)+len(w.Refuted)+len(w.Topology)+
		len(w.Anomalies)+len(w.RootCauses)+len(w.Techniques) > 0
}

// buildWarSituation 汇总本任务的作战态势。任何一路读失败都只是让对应块为空，
// 不阻断规划（态势是增强，不是前置条件）。
func (t *ToolSet) buildWarSituation() *warSituation {
	w := &warSituation{}
	if t == nil || t.ts == nil {
		return w
	}

	// ① 攻击树 + 原语：一次读两种 kind。
	nodes, _ := t.ts.ListByKinds([]string{db.KindAttackNode, db.KindPrimitive}, 500)
	var treeNodes, primNodes []*db.Node
	for _, n := range nodes {
		switch n.Kind {
		case db.KindAttackNode:
			treeNodes = append(treeNodes, n)
		case db.KindPrimitive:
			primNodes = append(primNodes, n)
		}
	}

	// ② 跳板：立足原语 + 持久化/会话类原语。
	seenFoothold := map[string]bool{}
	for _, p := range primNodes {
		pl := decodeNodePayload(p)
		pt := NormalizePrimitiveType(textOf(pl["ptype"]))
		if pt != PrimFoothold && pt != PrimInternalNet {
			continue
		}
		if p.State == db.StatePrimitiveInvalidated {
			continue
		}
		line := fmt.Sprintf("%s#%d %s", PrimitiveLabel(pt), p.ID, clipText(textOf(pl["summary"]), 40))
		if seenFoothold[line] {
			continue
		}
		seenFoothold[line] = true
		w.Footholds = append(w.Footholds, line)
		if len(w.Footholds) >= 4 {
			break
		}
	}

	// ③ 攻击树摘要：各态计数 + 活跃节点按 ROI 排序。
	w.Tree = renderAttackTreeBrief(treeNodes, primNodes)

	// ④ 弹药池：未消费原语（凭据/令牌/逆向规范/回调证明优先）。
	w.Ammo = renderAmmunitionBrief(primNodes)

	// ⑤ 原语链合成。
	w.Chains = synthesizeChainBrief(primNodes)

	// ⑥ 法医级失败归因 + ⑧ 证伪账本：共用一次反思查询（两个块都要读同一批终态记录）。
	reflections, _ := t.ts.RecentReflections(40)
	w.Blockers = renderBlockerBrief(reflections)
	w.Refuted = renderRefutedBrief(reflections)

	// ⑦ 时间阶梯：在跑意图按创建时长分档。
	w.Escalations = renderEscalationBrief(t)

	// ⑨ 信任拓扑：从任务资产聚合同 IP / 同指纹 / 认证锚点。
	w.Topology = renderTopologyBrief(t)

	// ⑩ 技术栈画像：从资产指纹与端口推断。
	w.Archetypes = t.detectTaskArchetypes()

	// ⑫ 问题层（v6）：未解释异常 + 根因分布。异常是"矛盾"的记忆，根因是
	// "设计缺陷"的记忆——planner 从缺口提问之外的第二种问题来源。
	w.Anomalies = renderAnomalyBrief(t)
	w.RootCauses = renderRootCauseBrief(t)

	// ⑬ 方法层（v6.1）：可迁移手法。让每个新意图都能看到本任务已经攒下的
	// 方法论，避免重复发明同一套 payload。
	w.Techniques = renderTechniqueBrief(t)

	// ⑪ 僵局反刍提示（Synthesis Round 的确定性触发）：
	// 多条链同时被阻断、或有链已到停车档时，最危险的行为是"换条路继续试"。
	// 正确动作是先回溯：冷区摘要、早期事实、历史流量里往往藏着被折叠的关键线索
	// （一条被忽略的报错、一个没跟进的端口、一条没串起来的低危原语）。
	if len(w.Blockers) >= 2 || containsStage(w.Escalations, "park") {
		w.Blockers = append(w.Blockers,
			"⟳反刍: 先 expand_digest/list_facts/traffic_search 复检冷区与历史流量，再决定换方向")
	}

	return w
}

// containsStage 判断阶梯列表里是否存在某档（"nudge"/"switch"/"split"/"park"）。
func containsStage(lines []string, stage string) bool {
	for _, l := range lines {
		if strings.Contains(l, stage+"(") {
			return true
		}
	}
	return false
}

func decodeNodePayload(n *db.Node) map[string]any {
	if n == nil || len(n.Payload) == 0 {
		return map[string]any{}
	}
	var p map[string]any
	_ = json.Unmarshal(n.Payload, &p)
	if p == nil {
		p = map[string]any{}
	}
	return p
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func intOf(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	}
	return 0
}

// renderAttackTreeBrief 输出「各态计数 + ROI 最高的活跃/待机节点」。
// parked 节点会与当前原语池交叉比对：缺的条件如果已经被某条原语满足，直接标
// 「⟳可重开」——这是 Auto-Unlock 的确定性实现，不依赖模型自己想起来。
func renderAttackTreeBrief(nodes []*db.Node, prims []*db.Node) []string {
	if len(nodes) == 0 {
		return nil
	}
	// 当前可用原语类型集合（用于判定 parked 的前置是否已满足）。
	avail := map[string]bool{}
	for _, p := range prims {
		if p.State == db.StatePrimitiveConsumed || p.State == db.StatePrimitiveInvalidated {
			continue
		}
		pl := decodeNodePayload(p)
		if pt := NormalizePrimitiveType(textOf(pl["ptype"])); pt != "" {
			avail[pt] = true
		}
	}
	counts := map[string]int{}
	type activeRow struct {
		id      int64
		tier    string
		surface string
		roi     float64
		text    string
		miss    string
	}
	var rows []activeRow
	for _, n := range nodes {
		counts[n.State]++
		pl := decodeNodePayload(n)
		tier := textOf(pl["tier"])
		roi, _ := pl["roi"].(float64)
		if roi == 0 {
			roi = float64(n.Priority)
		}
		switch n.State {
		case db.StateAttackActive, db.StateAttackParked, db.StateAttackProposed:
			rows = append(rows, activeRow{
				id:      n.ID,
				tier:    tier,
				surface: strings.ToLower(textOf(pl["surface"])),
				roi:     roi,
				text:    textOf(pl["title"]),
				miss:    textOf(pl["missing_prereq"]),
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].roi != rows[j].roi {
			return rows[i].roi > rows[j].roi
		}
		return rows[i].id < rows[j].id
	})
	head := fmt.Sprintf("树: active%d parked%d achieved%d failed%d",
		counts[db.StateAttackActive], counts[db.StateAttackParked],
		counts[db.StateAttackAchieved], counts[db.StateAttackFailed])
	if counts[db.StateAttackPruned] > 0 {
		head += fmt.Sprintf(" pruned%d", counts[db.StateAttackPruned])
	}
	out := []string{head}
	for i, r := range rows {
		if i >= 3 {
			break
		}
		line := fmt.Sprintf("#%d[%s] %s", r.id, NormalizeTier(r.tier), clipText(r.text, 26))
		// 机制节点（surface=mechanism）单独打标：它承载的是"系统隐含规则"的
		// 假设，不是一条打击路径——planner 看到它就该想到派生边界探测。
		if r.surface == "mechanism" {
			line = fmt.Sprintf("#%d[机制] %s", r.id, clipText(r.text, 26))
		}
		if r.miss != "" {
			line += " 缺:" + clipText(r.miss, 18)
			if unlock := prereqSatisfiedBy(r.miss, avail); unlock != "" {
				line += " ⟳可重开(有" + unlock + ")"
			}
		}
		out = append(out, line)
	}
	return out
}

// prereqSatisfiedBy 判断 parked 节点缺的前置是否已被现有原语满足。
// 返回命中的原语中文名（空串=未满足）。这是关键词级匹配，宁可少提示也不错提示。
func prereqSatisfiedBy(missing string, avail map[string]bool) string {
	if missing == "" || len(avail) == 0 {
		return ""
	}
	rules := []struct {
		ptype string
		words []string
	}{
		// 关键词刻意收紧：过宽的词（"密码"、"key"）会把「密码重置页」「keyboard」
		// 误判成前置已满足，给出错误的「⟳可重开」提示。
		{PrimCred, []string{"凭据", "口令", "账号", "password", "cred"}},
		{PrimToken, []string{"token", "令牌", "cookie", "会话", "密钥", "jwt", "api key"}},
		{PrimInternalNet, []string{"内网", "网段", "路由", "内网可达", "intranet"}},
		{PrimFoothold, []string{"shell", "立足", "执行权限", "命令执行", "foothold"}},
		{PrimReverseSpec, []string{"接口", "路由表", "签名", "参数结构", "逆向"}},
		{PrimSSRF, []string{"ssrf", "出网", "回连"}},
		{PrimLFI, []string{"文件读", "任意读", "lfi"}},
		{PrimUpload, []string{"上传", "写入点", "upload"}},
		{PrimOASTCallback, []string{"回显", "回调", "带外", "oast"}},
	}
	lower := strings.ToLower(missing)
	for _, r := range rules {
		if !avail[r.ptype] {
			continue
		}
		for _, w := range r.words {
			if strings.Contains(lower, strings.ToLower(w)) {
				return PrimitiveLabel(r.ptype)
			}
		}
	}
	return ""
}

// ammoPriority 是原语在弹药/工具块里的展示优先级：直接换身份/精确打击 >
// 内网与云面 > 读配置/落点 > 立足 > 拼面。数字越小越优先；未列出的类型
// 落到默认档 9。planner 的弹药块与 worker 的原语池共用这一张表。
var ammoPriority = map[string]int{
	PrimCred: 0, PrimToken: 1, PrimReverseSpec: 2,
	PrimSSRF: 3, PrimOASTCallback: 3,
	PrimLFI: 4, PrimUpload: 4, PrimInternalNet: 4,
	PrimFoothold: 5, PrimInfoLeak: 6, PrimStoredSink: 7, PrimWAFBypass: 8,
}

// renderAmmunitionBrief 输出未消费的高价值原语。
func renderAmmunitionBrief(nodes []*db.Node) []string {
	type row struct {
		rank int
		id   int64
		text string
	}
	var rows []row
	for _, n := range nodes {
		if n.State == db.StatePrimitiveConsumed || n.State == db.StatePrimitiveInvalidated {
			continue
		}
		pl := decodeNodePayload(n)
		pt := NormalizePrimitiveType(textOf(pl["ptype"]))
		if pt == "" {
			continue
		}
		r, ok := ammoPriority[pt]
		if !ok {
			r = 9
		}
		summary := textOf(pl["summary"])
		if summary == "" {
			summary = textOf(pl["target"])
		}
		rows = append(rows, row{rank: r, id: n.ID, text: fmt.Sprintf("#%d %s:%s", n.ID, PrimitiveLabel(pt), clipText(summary, 28))})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].rank != rows[j].rank {
			return rows[i].rank < rows[j].rank
		}
		return rows[i].id > rows[j].id
	})
	var out []string
	for i, r := range rows {
		if i >= 4 {
			break
		}
		out = append(out, r.text)
	}
	return out
}

// synthesizeChainBrief 把「已攥在手里的原语」组合成可执行的下一跳建议。
func synthesizeChainBrief(prims []*db.Node) []string {
	if len(prims) == 0 {
		return nil
	}
	have := map[string][]*db.Node{}
	haveSet := map[string]bool{}
	for _, n := range prims {
		// 已消费（用掉）与已失效的原语都不能再参与组合建议——否则 planner 会
		// 反复看到「用凭据横向」这类已经执行过的链，浪费一轮决策。
		if n.State == db.StatePrimitiveConsumed || n.State == db.StatePrimitiveInvalidated {
			continue
		}
		pl := decodeNodePayload(n)
		pt := NormalizePrimitiveType(textOf(pl["ptype"]))
		if pt != "" {
			have[pt] = append(have[pt], n)
			haveSet[pt] = true
		}
	}
	pick := func(pt string) *db.Node {
		v := have[pt]
		if len(v) == 0 {
			return nil
		}
		// 同类型多条时取最新（ID 最大）：新原语通常比旧原语更贴近当前战况
		// （旧的可能已被目标修补或失效）。
		best := v[0]
		for _, n := range v[1:] {
			if n.ID > best.ID {
				best = n
			}
		}
		return best
	}
	var out []string
	add := func(s string) {
		if len(out) < 4 {
			out = append(out, s)
		}
	}

	// 确定性组合优先：两个原语相乘比单原语下一跳更值钱。最多占 2 条（高权重
	// 组合往往同时存在，如「凭据×内网」+「立足点×凭据」），其余配额留给具体
	// 节点的单原语链。
	if combos := SynthesizeCombos(haveSet); len(combos) > 0 {
		add("[组合] " + combos[0])
		if len(combos) > 1 {
			add("[组合] " + combos[1])
		}
	}

	// 逆向规范优先级最高：拿到的是「可直接精确打击」的能力。
	if n := pick(PrimReverseSpec); n != nil {
		pl := decodeNodePayload(n)
		add(fmt.Sprintf("[逆向直打] #%d %s → 用还原签名/参数直接打隐藏接口", n.ID, clipText(textOf(pl["summary"]), 30)))
	}
	// 二阶盲打：存储型入口 + 回调证明。
	if sink := pick(PrimStoredSink); sink != nil {
		if cb := pick(PrimOASTCallback); cb != nil {
			add(fmt.Sprintf("[二阶盲打] 存储入口 #%d 投 OAST 载荷(#%d) → 等后台/异步触发 → oast_poll 收割", sink.ID, cb.ID))
		} else {
			add(fmt.Sprintf("[二阶盲打] 存储入口 #%d 未见回显 → 先 oast_token 铸探针，再投递归触发", sink.ID))
		}
	}
	// 文件读 → 取配置/密钥，转灰盒。
	if n := pick(PrimLFI); n != nil {
		add(fmt.Sprintf("[读配置] #%d 文件读 → 取 application.yml/.env/密钥 → 转凭据或伪造会话", n.ID))
	}
	// SSRF → 云元数据/内网。
	if n := pick(PrimSSRF); n != nil {
		add(fmt.Sprintf("[SSRF 内网] #%d → 打 169.254.169.254 元数据 / 内网未授权组件", n.ID))
	}
	// 凭据 → 同簇复用。
	if n := pick(PrimCred); n != nil {
		add(fmt.Sprintf("[凭据复用] #%d 凭据 → 对同簇管理面/SSH/DB/VPN 喷射（先低权后高权）", n.ID))
	}
	if n := pick(PrimToken); n != nil {
		add(fmt.Sprintf("[令牌重放] #%d 令牌 → auth_request 重放，换身份测越权", n.ID))
	}
	// 立足点 → 内网穿透。
	if n := pick(PrimFoothold); n != nil {
		add(fmt.Sprintf("[横向] #%d 立足点 → 地形摸排 + 凭据收割 + 代理隧道进内网", n.ID))
	}
	if n := pick(PrimInfoLeak); n != nil {
		add(fmt.Sprintf("[拼面] #%d 泄露线索 → 拼隐藏路由/管理面，按 crown>core>outer 排序打", n.ID))
	}
	return out
}

// renderBlockerBrief 从终态反思里取出 forensic 归因，并附绕过菜单。
func renderBlockerBrief(rs []db.IntentReflection) []string {
	if len(rs) == 0 {
		return nil
	}
	type row struct {
		class string
		sig   string
		dim   string
		id    int64
	}
	var rows []row
	seen := map[string]bool{}
	for _, r := range rs {
		if len(r.Payload) == 0 {
			continue
		}
		var p map[string]any
		if json.Unmarshal(r.Payload, &p) != nil {
			continue
		}
		class := textOf(p["blocker_class"])
		if class == "" {
			continue
		}
		sig := textOf(p["blocker_signature"])
		key := class + "|" + sig
		if seen[key] {
			continue
		}
		seen[key] = true
		rows = append(rows, row{class: class, sig: sig, dim: r.Dimension, id: r.IntentID})
		if len(rows) >= 3 {
			break
		}
	}
	var out []string
	for _, r := range rows {
		line := fmt.Sprintf("#%d %s", r.id, r.class)
		if r.sig != "" {
			line += "(" + clipText(r.sig, 18) + ")"
		}
		if menu := BypassMenu(r.class); len(menu) > 0 {
			line += " → " + clipText(menu[0], 34)
			// 第二条绕过建议也带上：高级黑客需要「换本质不同维度」的备选，
			// 只给一条会让模型在第一条失败后原地打转。
			if len(menu) > 1 {
				line += " / " + clipText(menu[1], 30)
			}
		}
		out = append(out, line)
	}
	return out
}

// renderEscalationBrief 扫描在跑意图的时长，标出达到阶梯阈值的。
//
// 时间基准用 updated_at 而不是 created_at：意图可能排很久才被领取，用创建时间
// 会把排队时长算成执行时长，制造大量假警报。ClaimIntent 把状态推成 running 时
// 会刷新 updated_at，之后每次写回也会刷新——它衡量的是"这条方向最近一次动了"。
func renderEscalationBrief(t *ToolSet) []string {
	if t == nil || t.ts == nil {
		return nil
	}
	rows, err := t.ts.DB().Query(`SELECT id, COALESCE(payload->>'summary',''), updated_at
FROM exploration_nodes
WHERE exploration_id=$1 AND kind='intent' AND state='running'
ORDER BY updated_at ASC LIMIT 5`, t.ts.ID())
	if err != nil {
		return nil
	}
	defer rows.Close()
	now := time.Now()
	var out []string
	for rows.Next() {
		var (
			id      int64
			summary string
			updated time.Time
		)
		if err := rows.Scan(&id, &summary, &updated); err != nil {
			continue
		}
		stage, advice := EscalationStage(now.Sub(updated))
		if stage == "" {
			continue
		}
		out = append(out, fmt.Sprintf("#%d %s(%s) %s",
			id, stage, clipText(summary, 18), clipText(advice, 22)))
		if len(out) >= 2 {
			break
		}
	}
	return out
}

// renderRefutedBrief 聚合已证伪的 (资产×维度)。
func renderRefutedBrief(rs []db.IntentReflection) []string {
	if len(rs) == 0 {
		return nil
	}
	counts := map[string]int{}
	order := []string{}
	for _, r := range rs {
		if r.Success || r.WroteBack > 0 {
			continue
		}
		if r.Dimension == "" || len(r.AssetIDs) == 0 {
			continue
		}
		for _, aid := range r.AssetIDs {
			k := RefutedKey(aid, r.Dimension)
			if counts[k] == 0 {
				order = append(order, k)
			}
			counts[k]++
		}
	}
	var out []string
	for i, k := range order {
		if i >= 3 {
			break
		}
		parts := strings.SplitN(k, "|", 2)
		out = append(out, fmt.Sprintf("a%s×%s(%d次)", parts[0], parts[1], counts[k]))
	}
	return out
}

// renderTopologyBrief 从任务资产聚合共享基础设施与认证锚点。
func renderTopologyBrief(t *ToolSet) []string {
	if t.as == nil || t.taskID <= 0 {
		return nil
	}
	svcs, err := t.as.QueryByTask(t.taskID, "service", 300, 0)
	if err != nil || len(svcs) == 0 {
		return nil
	}
	techClusters := map[string]int{}
	mgmt := []string{}
	// 共享基础设施（v5.1）：同 IP 多域名 / 同 C 段是「用现有资产发现新攻击面」
	// 的关键边——同主机上的兄弟站点共享信任边界，打穿一个往往能横向到另一个。
	ipDomains := map[string][]string{}
	cseg := map[string]int{}
	fav := map[string][]string{}
	// IP 资产的 BoundDomains 是「同 IP 多域名」最直接的数据源（service 资产
	// 不一定带 IP 字段）。先灌进来，再用 service 资产补充。
	if ips, err := t.as.QueryByTask(t.taskID, "ip", 200, 0); err == nil {
		for _, a := range ips {
			if a.IP != "" && len(a.BoundDomains) > 0 {
				ipDomains[a.IP] = append(ipDomains[a.IP], a.BoundDomains...)
			}
		}
	}
	for _, a := range svcs {
		for _, tech := range a.Technologies {
			tech = strings.ToLower(strings.TrimSpace(tech))
			if tech == "" {
				continue
			}
			techClusters[tech]++
		}
		u := strings.ToLower(a.URL)
		for _, kw := range []string{"/admin", "/manager", "/console", "/actuator", "/swagger", "/graphql", "/druid"} {
			if strings.Contains(u, kw) && len(mgmt) < 3 {
				mgmt = append(mgmt, fmt.Sprintf("#%d %s", a.ID, clipText(a.URL, 34)))
				break
			}
		}
		if a.IP != "" && a.Domain != "" {
			ipDomains[a.IP] = append(ipDomains[a.IP], a.Domain)
		}
		if a.CSegment != "" {
			cseg[a.CSegment]++
		}
		if a.FaviconMMH3 != "" {
			fav[a.FaviconMMH3] = append(fav[a.FaviconMMH3], a.URL)
		}
	}
	var out []string
	// 同技术栈成簇 = 同族漏洞可批量迁移。
	type tc struct {
		tech string
		n    int
	}
	var tops []tc
	for k, v := range techClusters {
		if v >= 2 {
			tops = append(tops, tc{k, v})
		}
	}
	sort.Slice(tops, func(i, j int) bool {
		if tops[i].n != tops[j].n {
			return tops[i].n > tops[j].n
		}
		return tops[i].tech < tops[j].tech
	})
	if len(tops) > 0 {
		var parts []string
		for i, x := range tops {
			if i >= 2 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s×%d", x.tech, x.n))
		}
		out = append(out, "同栈簇: "+strings.Join(parts, " | "))
	}
	// 同 IP 多域名（最多 1 组，按 IP 排序保证确定性）。
	var ipKeys []string
	for ip, doms := range ipDomains {
		if len(doms) >= 2 {
			ipKeys = append(ipKeys, ip)
		}
	}
	sort.Strings(ipKeys)
	if len(ipKeys) > 0 {
		doms := ipDomains[ipKeys[0]]
		if len(doms) > 2 {
			doms = doms[:2]
		}
		out = append(out, fmt.Sprintf("同IP %s: %s", ipKeys[0], strings.Join(doms, ",")))
	}
	// 同 C 段（≥3 台才提示，避免噪声）。
	var segKeys []string
	for seg, n := range cseg {
		if n >= 3 {
			segKeys = append(segKeys, seg)
		}
	}
	sort.Strings(segKeys)
	if len(segKeys) > 0 {
		out = append(out, fmt.Sprintf("同C段 %s ×%d", segKeys[0], cseg[segKeys[0]]))
	}
	// 同 favicon（≥2 个 URL 才提示）：同图标 = 同系统/同模板，漏洞可批量迁移。
	var favKeys []string
	for h, urls := range fav {
		if len(urls) >= 2 {
			favKeys = append(favKeys, h)
		}
	}
	sort.Strings(favKeys)
	if len(favKeys) > 0 {
		out = append(out, fmt.Sprintf("同favicon %s ×%d", favKeys[0], len(fav[favKeys[0]])))
	}
	if len(mgmt) > 0 {
		out = append(out, "管理面: "+strings.Join(mgmt, " | "))
	}
	return out
}

// detectTaskArchetypes 从任务资产推断技术栈画像。
func (t *ToolSet) detectTaskArchetypes() []string {
	if t.as == nil || t.taskID <= 0 {
		return nil
	}
	svcs, err := t.as.QueryByTask(t.taskID, "service", 200, 0)
	if err != nil || len(svcs) == 0 {
		return nil
	}
	var techs []string
	var urls []string
	var ports []int
	for _, a := range svcs {
		techs = append(techs, a.Technologies...)
		if a.URL != "" {
			urls = append(urls, a.URL)
		}
		if a.Port != nil {
			ports = append(ports, *a.Port)
		}
	}
	return DetectArchetypes(techs, ports, urls)
}

// renderP0 渲染最高优先级块：跳板、阻断、阶梯、链。
// 这四类直接决定"下一步该干什么"，任何预算下都不能省。链块（原语组合）是
// 「两个 Low 拼成一条 High」的确定性建议，与跳板/阻断同级——放在 P1 会被
// 56 字符截到只剩一条，planner 看不到第二条组合机会。
func (w *warSituation) renderP0(textCap int) string {
	var b strings.Builder
	capText := func(s string, n int) string { return clipText(s, indexCap(textCap, n)) }
	if len(w.Footholds) > 0 {
		b.WriteString("跳板: " + capText(strings.Join(w.Footholds, " | "), 120) + "\n")
	}
	if len(w.Blockers) > 0 {
		b.WriteString("阻断: " + capText(strings.Join(w.Blockers, " | "), 130) + "\n")
	}
	if len(w.Escalations) > 0 {
		b.WriteString("阶梯: " + capText(strings.Join(w.Escalations, " | "), 110) + "\n")
	}
	if len(w.Chains) > 0 {
		// 链块是「两个 Low 拼成一条 High」的确定性建议，150 字符只够显示 2 条；
		// 扩到 300 让 planner 每轮至少看到 4–5 条组合机会，避免只盯着第一条。
		b.WriteString("链: " + capText(strings.Join(w.Chains, " | "), 300) + "\n")
	}
	// 异常块放 P0：未解释的矛盾是原创问题的原料，不能像 P1 那样被预算挤掉。
	if len(w.Anomalies) > 0 {
		b.WriteString("异常: " + capText(strings.Join(w.Anomalies, " | "), 120) + "\n")
	}
	return b.String()
}

// renderP1 渲染战略块：画像、攻击树、弹药、拓扑、证伪。
func (w *warSituation) renderP1(textCap int) string {
	var b strings.Builder
	capText := func(s string, n int) string { return clipText(s, indexCap(textCap, n)) }
	if len(w.Archetypes) > 0 {
		var names []string
		for _, a := range w.Archetypes {
			names = append(names, ArchetypeLabel(a))
		}
		line := "画像: " + strings.Join(names, " + ")
		// 多画像目标（如 Java 企业栈 + SPA/API）需要两套战法：只显示第一个画像的
		// playbook 会让 planner 漏掉另一条主战线。拼接前两个画像的关键动作，
		// 各截 36 字符——P1 预算有限，取前段足够点出主攻方向。
		var pbs []string
		for i, a := range w.Archetypes {
			if i >= 2 {
				break
			}
			if pb := ArchetypePlaybook(a); pb != "" {
				pbs = append(pbs, clipText(pb, 36))
			}
		}
		if len(pbs) > 0 {
			line += " ▸ " + strings.Join(pbs, " / ")
		}
		b.WriteString(line + "\n")
	}
	if len(w.Tree) > 0 {
		// 树块固定 100 字符（不随 P1 的 56 压缩）：head 计数 + 2 个 ROI 节点，
		// 是 planner 判断「哪条链推进到哪」的直接依据。P1 预算吃紧时整块被丢，
		// 不存在再压一层的需求。
		b.WriteString(clipText(strings.Join(w.Tree, " | "), 100) + "\n")
	}
	if len(w.Ammo) > 0 {
		// 弹药块固定 80 字符（不随 P1 的 56 压缩）：未消费的凭据/令牌/SSRF 是
		// 「下一步能打什么」的直接答案，56 字符只显示 1-2 条，会漏掉高价值弹药。
		b.WriteString("弹药: " + clipText(strings.Join(w.Ammo, " | "), 80) + "\n")
	}
	if len(w.Topology) > 0 {
		// 拓扑块固定 120 字符：同 IP 旁站/同栈簇/同 favicon 是攻击面扩展的边，
		// 80 字符只显示 1–2 条，worker 与 planner 都会漏掉其余线索。
		b.WriteString(clipText(strings.Join(w.Topology, " | "), 120) + "\n")
	}
	if len(w.RootCauses) > 0 {
		b.WriteString("根因: " + capText(strings.Join(w.RootCauses, " | "), 90) + "\n")
	}
	if len(w.Techniques) > 0 {
		b.WriteString("手法: " + capText(strings.Join(w.Techniques, " | "), 100) + "\n")
	}
	if len(w.Refuted) > 0 {
		b.WriteString("证伪: " + capText(strings.Join(w.Refuted, " | "), 90) + "\n")
	}
	return b.String()
}
