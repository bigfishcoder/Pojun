package agent

// 攻击链自动续跳（v0.7.0）：report_finding 成功后，按漏洞类别自动派一条
// 「继续打穿」的意图，把「漏洞存在」推进到「拿到影响」。
//
// ## 为什么需要它
//
// 客户反馈的核心缺陷是「到瓶颈就放弃，不会自己想办法打出利用」。现场事实：
// worker 能确认漏洞（267 次 report_finding），但确认之后**没有下一步**——
// planner 下一轮看到的是「已有漏洞」，容易转去补覆盖面，而不是利用它。
//
// 这里做确定性续跳：高风险漏洞入库后立刻生成一条继任意图（维度=下一跳），
// 锚在该 finding 节点上。规划者仍然掌握全局（可 steer/kill/改编排），但
// 「从存在到影响」这一步不再取决于模型是否想起来。

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chu0119/pojun/db"
)

// chainNext 返回某维度对应的下一跳维度与目标描述（空=不续跳）。
func chainNext(dim string) (string, string) {
	switch dim {
	case dimInjection:
		return dimDataExport, "用已确认的注入点导出数据/凭据（只读取证）：拿到可交付的库表、账号或配置证据，并评估影响范围"
	case dimUpload, dimRCE:
		return dimCredReuse, "利用已确认的命令执行/上传点在目标主机收集凭据与配置（只读），确认权限级别与内网可达面"
	case dimAuthz:
		return dimDataExport, "用已确认的越权点回读他人数据（限证明所需），并验证改状态/改价的业务影响"
	case dimSSRF:
		return dimRecon, "用 SSRF 探测内网服务与云元数据，找出下一跳可打的服务"
	case dimCredReuse:
		return dimLateral, "用已拿到的凭据尝试横向下一个系统（先确认目标在打击边界内）"
	case dimPayment:
		return dimDataExport, "验证支付/订单状态机被篡改后能产生多少实际影响（测试订单、金额、回调），取证后停止"
	case dimPrivesc:
		return dimDataExport, "提权后只读取证：确认可访问的敏感数据与持久化位置，不做破坏性操作"
	default:
		return "", ""
	}
}

// dispatchChainIntent 生成继任意图。返回 (intentID, note)。intentID<=0 时 note 说明原因。
// missing 是 SRC 证据审查列出的缺口；有缺口时续跳目标优先补齐影响证明，而不是泛泛“再打穿”。
func (t *ToolSet) dispatchChainIntent(vulnclass, name, summary, severity string, assetIDs []int64, findingNodeID, intentID int64, missing []string) (int64, string) {
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev != "critical" && sev != "high" {
		return 0, ""
	}
	dim := inferDimension(vulnclass + " " + name + " " + summary)
	nextDim, goal := chainNext(dim)
	if nextDim == "" {
		if len(missing) == 0 {
			return 0, ""
		}
		// 维度不在续跳表里（如信息泄露/未知类），但证据缺口很明确：
		// 仍然派一条取数/影响证明意图，避免高危 finding 停在存在性。
		nextDim = dimDataExport
		goal = "补齐该漏洞的完整危害证据"
	}
	// 证据缺口优先：高/危漏洞只有“存在性”时，续跳第一目标是把危害证明补齐。
	if len(missing) > 0 {
		goal = "补齐该漏洞的完整危害证据：" + strings.Join(missing, "、") +
			"；要求原始请求/响应、真实数据条数与敏感字段、权限矩阵或自建测试对象的写测试回读，不脱敏；补不齐就明确记录阻塞原因。"
	}
	// 摘要必须具体：带上漏洞名与维度，避免和别的意图撞车被 dedupe 掉。
	// name 可能为空（模型只给了 summary），回落到 summary 前 40 字。
	label := strings.TrimSpace(name)
	if label == "" {
		label = trimForSummary(strings.TrimSpace(summary), 40)
	}
	sum := fmt.Sprintf("利用「%s」继续打穿：%s", trimForSummary(label, 40), goal)
	it := intentItem{Summary: sum, Dimension: nextDim, Priority: 8}
	for _, id := range assetIDs {
		if raw, err := json.Marshal(id); err == nil {
			it.AssetIDs = append(it.AssetIDs, raw)
		}
	}
	if findingNodeID > 0 {
		if raw, err := json.Marshal(findingNodeID); err == nil {
			it.ParentIDs = append(it.ParentIDs, raw)
		}
	}
	id, err := t.addOneIntent(it)
	if err != nil {
		return 0, "攻击链续跳未派： " + err.Error()
	}
	return id, fmt.Sprintf("已自动派继任意图 #%d（维度=%s）：从「漏洞存在」推进到「拿到影响」。", id, nextDim)
}

func trimForSummary(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// ── finding 级联（A+B→C）──────────────────────────────────────────
//
// 单 finding 续跳只回答「这个洞下一步打什么」。高级黑帽真正值钱的动作是
// **把两个已确认能力相乘**：越权进后台 + 已有上传点 = RCE；SSRF + 已有凭据 =
// 内网管理面登录。这里把「新 finding 维度 × 已有原语类型 → 组合链」固化成
// 确定性表，命中就额外派一条组合意图（priority 9，高于单 finding 续跳）。
type findingComboRule struct {
	dim     string // 新 finding 的维度
	prim    string // 已有可用原语类型
	nextDim string // 组合链的目标维度
	goal    string // 组合链要做什么
}

var findingComboRules = []findingComboRule{
	{dimAuthz, PrimUpload, dimRCE, "用越权/未授权会话进入后台，复用已有上传落点落 WebShell，验证 RCE"},
	{dimAuthz, PrimCred, dimLateral, "用越权点 + 已有凭据横向到同簇管理面，扩大控制面"},
	{dimSSRF, PrimCred, dimLateral, "用 SSRF 打内网服务，配合已有凭据登录内网管理面"},
	{dimSSRF, PrimInternalNet, dimLateral, "用 SSRF 探测内网，结合已确认内网可达段打未授权组件"},
	{dimInjection, PrimCred, dimCredReuse, "用注入点读库内凭据/配置，配合已有凭据横向"},
	{dimInjection, PrimLFI, dimDataExport, "用注入点 + 文件读能力取源码/配置，转灰盒"},
	{dimUpload, PrimLFI, dimRCE, "用上传落点 + 文件读能力读配置拿密钥，或写配置转 RCE"},
	{dimUpload, PrimFoothold, dimLateral, "用上传落点 + 已有立足点巩固 WebShell 并横向"},
	{dimRCE, PrimCred, dimLateral, "用命令执行收割凭据，配合已有凭据横向"},
	{dimRCE, PrimInternalNet, dimLateral, "用命令执行 + 内网可达段做代理隧道横向"},
	// LFI 的 finding 维度归 upload（dimensionInferRules 把「文件包含」归到 upload）。
	{dimUpload, PrimUpload, dimRCE, "用文件读/上传落点写配置或落马，转 RCE"},
	{dimDataExport, PrimCred, dimDataExport, "用取数能力 + 已有凭据扩大数据面"},
	{dimPrivesc, PrimCred, dimLateral, "提权后配合已有凭据做域内横向"},
}

// dispatchComboIntent 检查「新 finding × 已有原语」能否拼成更强的链，命中就
// 派一条组合意图。返回 (intentID, note)；未命中返回 (0, "")。
func (t *ToolSet) dispatchComboIntent(dim, name, summary string, assetIDs []int64, findingNodeID int64) (int64, string) {
	if t == nil || t.ts == nil || dim == "" {
		return 0, ""
	}
	nodes, err := t.ts.ListByKind(db.KindPrimitive, 200)
	if err != nil || len(nodes) == 0 {
		return 0, ""
	}
	have := map[string]*db.Node{}
	for _, n := range nodes {
		if n.State == db.StatePrimitiveConsumed || n.State == db.StatePrimitiveInvalidated {
			continue
		}
		pl := decodeNodePayload(n)
		pt := NormalizePrimitiveType(textOf(pl["ptype"]))
		if pt != "" && have[pt] == nil {
			have[pt] = n
		}
	}
	for _, r := range findingComboRules {
		if r.dim != dim {
			continue
		}
		pn := have[r.prim]
		if pn == nil {
			continue
		}
		label := strings.TrimSpace(name)
		if label == "" {
			label = trimForSummary(strings.TrimSpace(summary), 40)
		}
		sum := fmt.Sprintf("组合链：已确认「%s」+ 已有%s #%d → %s",
			trimForSummary(label, 40), PrimitiveLabel(r.prim), pn.ID, r.goal)
		it := intentItem{Summary: sum, Dimension: r.nextDim, Priority: 9}
		for _, id := range assetIDs {
			if raw, err := json.Marshal(id); err == nil {
				it.AssetIDs = append(it.AssetIDs, raw)
			}
		}
		if findingNodeID > 0 {
			if raw, err := json.Marshal(findingNodeID); err == nil {
				it.ParentIDs = append(it.ParentIDs, raw)
			}
		}
		// 原语节点不能作为意图 parent（addOneIntent 只接受 fact/finding 锚点），
		// 原语 ID 已写进 summary，血缘通过文字保留。
		id, err := t.addOneIntent(it)
		if err != nil {
			return 0, "组合链未派：" + err.Error()
		}
		return id, fmt.Sprintf("已自动派组合链意图 #%d（%s×%s）：把两个已确认能力拼成一条更强的链。",
			id, DimensionLabel(dim), PrimitiveLabel(r.prim))
	}
	return 0, ""
}

// ── finding×finding 级联（A+B→C）──────────────────────────────────
//
// 单 finding 续跳回答「这个洞下一步打什么」，finding×原语回答「这个洞配上
// 已有能力能做什么」。还缺一层：**两个已确认漏洞相乘**——SSRF 已确认 + 内网
// 侦察已确认 = 内网渗透链；越权已确认 + 上传已确认 = 后台 RCE。这里把
// 「finding 维度 × finding 维度 → 攻击链」固化成确定性表，命中就派组合意图。
type findingPairRule struct {
	A, B    string // 两个 finding 维度
	nextDim string
	goal    string
}

var findingPairRules = []findingPairRule{
	{dimSSRF, dimRecon, dimLateral, "SSRF 已确认 + 内网侦察已确认 → 打内网未授权组件，把 SSRF 升级成内网渗透"},
	{dimAuthz, dimUpload, dimRCE, "越权已确认 + 上传已确认 → 用越权会话进后台复用上传点，落 WebShell 转 RCE"},
	{dimInjection, dimDataExport, dimCredReuse, "注入已确认 + 取数已确认 → 从库内取凭据/配置，复用横向"},
	{dimDataExport, dimAuthz, dimLateral, "信息泄露/未授权读已确认 + 越权已确认 → 用泄露的凭据/路径接管后台"},
	{dimUpload, dimRCE, dimLateral, "上传已确认 + 命令执行已确认 → 巩固立足点并横向"},
	{dimPrivesc, dimCredReuse, dimLateral, "提权已确认 + 凭据复用已确认 → 域内横向"},
}

// dispatchPairIntent 检查「新 finding × 已有 finding」能否拼成攻击链。返回
// (intentID, note)；未命中返回 (0, "")。
func (t *ToolSet) dispatchPairIntent(dim, name, summary string, assetIDs []int64, findingNodeID int64) (int64, string) {
	if t == nil || t.ts == nil || dim == "" {
		return 0, ""
	}
	nodes, err := t.ts.ListByKind(db.KindFinding, 100)
	if err != nil || len(nodes) == 0 {
		return 0, ""
	}
	// 按任务过滤 + 推断已有 finding 的维度（同维度只留最新一条）。
	have := map[string]*db.Node{}
	for _, n := range nodes {
		if n.ID == findingNodeID {
			continue // 跳过自己
		}
		if t.taskID > 0 && n.SourceTaskID > 0 && n.SourceTaskID != t.taskID {
			continue
		}
		pl := decodeNodePayload(n)
		d := inferDimension(textOf(pl["vulnclass"]) + " " + textOf(pl["name"]) + " " + textOf(pl["summary"]))
		if d != "" && have[d] == nil {
			have[d] = n
		}
	}
	for _, r := range findingPairRules {
		if r.A != dim && r.B != dim {
			continue
		}
		other := r.A
		if r.A == dim {
			other = r.B
		}
		fn := have[other]
		if fn == nil {
			continue
		}
		label := strings.TrimSpace(name)
		if label == "" {
			label = trimForSummary(strings.TrimSpace(summary), 40)
		}
		sum := fmt.Sprintf("组合链：已确认「%s」+ 已有 finding #%d（%s）→ %s",
			trimForSummary(label, 40), fn.ID, DimensionLabel(other), r.goal)
		it := intentItem{Summary: sum, Dimension: r.nextDim, Priority: 9}
		for _, id := range assetIDs {
			if raw, err := json.Marshal(id); err == nil {
				it.AssetIDs = append(it.AssetIDs, raw)
			}
		}
		if findingNodeID > 0 {
			if raw, err := json.Marshal(findingNodeID); err == nil {
				it.ParentIDs = append(it.ParentIDs, raw)
			}
		}
		if raw, err := json.Marshal(fn.ID); err == nil {
			it.ParentIDs = append(it.ParentIDs, raw)
		}
		id, err := t.addOneIntent(it)
		if err != nil {
			return 0, "finding 组合链未派：" + err.Error()
		}
		return id, fmt.Sprintf("已自动派 finding 组合链意图 #%d（%s×%s）：两个已确认漏洞拼成一条攻击链。",
			id, DimensionLabel(dim), DimensionLabel(other))
	}
	return 0, ""
}
