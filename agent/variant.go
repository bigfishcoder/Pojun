package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/chu0119/pojun/db"
)

// 变体分析意图族（v0.4.94 经验层，方向调研批次三）：validator PASS 的 critical/high
// 漏洞上报时，用资产 SimHash 找同 root_domain 下「同模式」端点，自动派 1-2 条
// 「变体验证」意图——Naptime 变体分析 + 同族迁移（planner.go:397）的确定性下限。
// planner 的 prompt 纪律保留；代码派生保证哪怕模型不自觉，变体也会被扫到。

// validateMarkerRE 与 evidence_check 的机验项同一套标记格式。
var validateMarkerRE = regexp.MustCompile(`validate:[0-9a-f]{8}:pass`)

// host 注入的 db 通道（assembly.go 接线）。nil = 不介入（经验层整体关闭）。
var (
	// CapturePlaybookFn 校验通过的 critical/high 上报 → playbook 入库。
	CapturePlaybookFn func(taskID int64, findingID int64, marker string) (int64, error)
	// FindingAssetInfoFn 查 finding 绑定资产的分簇信息（root_domain/simhash/techs/URL/资产ID）。
	FindingAssetInfoFn func(findingID int64) (rootDomain string, simhash int64, techs []string, assetURL string, assetID int64, ok bool)
	// SimilarEndpointsFn 同簇端点查询（db.SimilarHTTPEndpoints）。
	SimilarEndpointsFn func(taskID int64, rootDomain string, simhash int64, excludeID int64, limit int) ([]db.Asset, error)
	// SimilarTechEndpointsFn 同技术栈端点查询（db.SimilarTechEndpoints）。
	SimilarTechEndpointsFn func(taskID int64, techs []string, excludeID int64, limit int) ([]db.Asset, error)
	// VariantIntentsEnabledFn settings 开关（默认开）。
	VariantIntentsEnabledFn func() bool
)

// ValidateMarkerFromEvidence 提取 evidence 里的机验标记（第一个）。
func ValidateMarkerFromEvidence(evidence string) string {
	if m := validateMarkerRE.FindString(evidence); m != "" {
		return m
	}
	return ""
}

// variantCandidate 是一条变体候选与它的来源证据（SimHash 同簇 / 同技术栈）。
type variantCandidate struct {
	asset db.Asset
	kind  string
}

func variantCandidates(taskID int64, rootDomain string, simhash int64, techs []string, srcAssetID int64) []variantCandidate {
	var cands []variantCandidate
	seen := map[int64]bool{}
	if rootDomain != "" && simhash != 0 && SimilarEndpointsFn != nil {
		if list, err := SimilarEndpointsFn(taskID, rootDomain, simhash, srcAssetID, 2); err == nil {
			for _, a := range list {
				if a.ID != 0 && !seen[a.ID] {
					seen[a.ID] = true
					cands = append(cands, variantCandidate{asset: a, kind: "endpoint_simhash"})
				}
			}
		}
	}
	if len(cands) < 2 && len(techs) > 0 && SimilarTechEndpointsFn != nil {
		if list, err := SimilarTechEndpointsFn(taskID, techs, srcAssetID, 2-len(cands)); err == nil {
			for _, a := range list {
				if a.ID != 0 && !seen[a.ID] {
					seen[a.ID] = true
					cands = append(cands, variantCandidate{asset: a, kind: "tech_stack"})
				}
			}
		}
	}
	return cands
}

// DispatchVariantIntents 派发变体验证意图族（报告回调调用）。
// 门禁：开关开 + severity≥high + evidence 含机验 PASS 标记 + 有绑定资产；
// 候选 = 同簇端点 / 同技术栈 / 同根因跨面（v6，排除源资产），取 2 个；
// 防重派复用 FindSimilarOpenIntent（经 addOneIntent 的既有三闸）。
// 返回派发数量与提示（进 finding 回执）。
func DispatchVariantIntents(ts *ToolSet, vulnClass, severity, evidence, rootCauseClass string, findingNodeID, intentID int64, assetIDs []int64) (int, string) {
	if VariantIntentsEnabledFn == nil || !VariantIntentsEnabledFn() {
		return 0, ""
	}
	if severity != "critical" && severity != "high" {
		return 0, ""
	}
	marker := ValidateMarkerFromEvidence(evidence)
	if marker == "" {
		return 0, "" // 没有机验证据不派变体——先做程序化验证
	}
	if FindingAssetInfoFn == nil || ts == nil {
		return 0, ""
	}
	findingID := findingNodeID
	rootDomain, simhash, techs, _, srcAssetID, ok := FindingAssetInfoFn(findingID)
	if !ok || srcAssetID == 0 {
		return 0, ""
	}
	cands := variantCandidates(ts.taskID, rootDomain, simhash, techs, srcAssetID)
	// 同根因跨面（v6）：SimHash/技术栈候选是"几何邻近"，根因候选是"因果邻近"。
	// 同一设计缺陷往往在同一系统的多个面上各有投影（管理面/API 面/内网面），
	// 候选不足 2 条时补一条，避免只做同簇扩散。
	if len(cands) < 2 && rootCauseClass != "" && rootCauseClass != RCAOther {
		if a, ok := rootCauseFaceCandidate(ts, rootDomain, assetIDs); ok {
			cands = append(cands, variantCandidate{asset: *a, kind: "root_cause_face"})
		}
	}
	if len(cands) == 0 {
		return 0, ""
	}
	dispatched, notes := 0, ""
	for _, vc := range cands {
		cand, kind := vc.asset, vc.kind
		label := cand.URL
		if label == "" {
			label = cand.Domain
		}
		if label == "" {
			label = "资产 #" + strconv.FormatInt(cand.ID, 10)
		}
		var summary, hypothesis, criteria string
		switch kind {
		case "tech_stack":
			summary = "变体验证：在 " + label + " 复现 " + vulnClass + " 同模式（同技术栈资产）"
			hypothesis = "同技术栈（" + strings.Join(techs, "/") + "）的资产常复用同一框架/实现，存在同漏洞变体"
			criteria = "validate_finding 在该资产输出 pass 标记（同漏洞类同探针），或确认其实现不同/已修复并写回 fact"
		case "root_cause_face":
			summary = "同根因跨面验证：在 " + label + " 验证「" + RootCauseClassLabel(rootCauseClass) + "」类根因（" + vulnClass + " 的机制假设）"
			hypothesis = "同一设计缺陷（根因类 " + rootCauseClass + "）通常在同一系统的多个面上各有投影；该资产属于同域另一面，可能存在同根因的不同入口"
			criteria = "validate_finding 在该面输出同类根因的 pass 标记，或确认该面机制不同/已修复并写回 fact"
		default:
			summary = "变体验证：在 " + label + " 复现 " + vulnClass + " 同模式（同簇端点，SimHash 汉明距离 ≤6）"
			hypothesis = "同 root_domain 下结构同模式的端点大概率复用同一实现，存在同漏洞变体"
			criteria = "validate_finding 在该端点输出 pass 标记（同漏洞类同探针），或确认该端点实现不同/已修复并写回 fact"
		}
		item := intentItem{
			Summary:         summary,
			Dimension:       inferDimension(vulnClass + " " + summary),
			Priority:        6,
			AssetIDs:        []json.RawMessage{json.RawMessage(strconv.FormatInt(cand.ID, 10))},
			ParentIDs:       []json.RawMessage{json.RawMessage(strconv.FormatInt(findingNodeID, 10))},
			Hypothesis:      hypothesis,
			SuccessCriteria: criteria,
		}
		if nid, err := ts.addOneIntent(item); err == nil && nid > 0 {
			dispatched++
			if ts.ts != nil {
				_ = ts.ts.Link(findingNodeID, "variant_of", nid)
			}
			notes += " 变体意图 #" + strconv.FormatInt(nid, 10) + " → " + label + "（" + kind + "）。"
		}
	}
	if dispatched > 0 {
		notes = "已自动派发 " + itoaVariant(dispatched) + " 条变体验证意图（同簇 / 同技术栈 / 同根因跨面）。" + notes
	}
	return dispatched, notes
}

// rootCauseFaceCandidate 找「同任务、同根域、尚未被本次 finding 覆盖」的一个
// 服务资产，作为同根因跨面验证的落点。找不到返回 false（不硬凑）。
func rootCauseFaceCandidate(ts *ToolSet, rootDomain string, findingAssetIDs []int64) (*db.Asset, bool) {
	if ts == nil || ts.as == nil || ts.taskID <= 0 {
		return nil, false
	}
	svcs, err := ts.as.QueryByTask(ts.taskID, "service", 300, 0)
	if err != nil {
		return nil, false
	}
	known := map[int64]bool{}
	for _, id := range findingAssetIDs {
		known[id] = true
	}
	for _, a := range svcs {
		if a == nil || a.ID == 0 || known[a.ID] || strings.TrimSpace(a.URL) == "" {
			continue
		}
		if rootDomain != "" && a.RootDomain != "" && a.RootDomain != rootDomain {
			continue
		}
		return a, true
	}
	return nil, false
}

func itoaVariant(n int) string { return strconv.Itoa(n) }

// PlaybookInjectEnabledFn settings 开关（默认开）：planner 态势是否注入历史先例。
var PlaybookInjectEnabledFn func() bool

// MatchPlaybooksFn 检索先例（db.MatchPlaybooks）。nil = 经验层关闭。
var MatchPlaybooksFn func(taskID int64, vulnClass string, techs []string, rootDomain string, limit int) []db.Playbook

// TaskRootAndTechsFn 任务根域与资产技术栈快照（planner 注入的匹配键）。
var TaskRootAndTechsFn func(taskID int64) (rootDomain string, techs []string)

// renderPlaybookPriorities 组装「历史成功先例」态势块（planner 每轮注入）。
// 无匹配/开关关/钩子未接线 → 空串。
func renderPlaybookPriorities(taskID int64) string {
	if PlaybookInjectEnabledFn == nil || !PlaybookInjectEnabledFn() || MatchPlaybooksFn == nil || TaskRootAndTechsFn == nil || taskID <= 0 {
		return ""
	}
	rootDomain, techs := TaskRootAndTechsFn(taskID)
	pbs := MatchPlaybooksFn(taskID, "", techs, rootDomain, 3) // 空 vulnclass → 走 techs 交集优先
	if len(pbs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【历史成功先例（playbook 武器库：同类目标已验证成功的攻击链，可直接参考复用）】：\n")
	for _, p := range pbs {
		fmt.Fprintf(&b, "- %s（%s/%s，同域=%v，复用 %d 次）：", p.Name, p.VulnClass, p.Severity, p.RootDomain == rootDomain, p.UsedCount)
		if len(p.Steps) > 0 {
			fmt.Fprintf(&b, "%s", clipStrVariant(p.Steps[0].Intent, 160))
		}
		if p.URLPattern != "" {
			fmt.Fprintf(&b, " · 路径模式 /%s", p.URLPattern)
		}
		b.WriteString("\n")
	}
	b.WriteString("（若当前资产结构与之同构，优先复用该打法；参考过的先例不必重复确认——直接按它派验证意图。）\n")
	return b.String()
}

// clipStrVariant 截断文案（经验层内部用，避免与 db 层重名）。
func clipStrVariant(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
