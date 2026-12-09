package agent

// 作战层工具（v5）：攻击树与能力原语。
//
// 主干原本只有「意图列表」这一种战略记忆。意图是线性的、一次性的，无法表达
// 「A 和 B 都做完才能打 C」（AND 前置）、「A 打不通就走 B」（OR 备选）、
// 「这条链缺管理员 Cookie，先挂着」（parked）。而高级黑帽脑子里始终是一张
// 带前置条件的树，不是一列待办。
//
// 两个工具的分工：
//   - manage_attack_tree：维护攻击树节点（假设 / 分层 / ROI / 证据 / 状态迁移）
//   - register_primitive：把「攥在手里的下一跳能力」沉淀成可合成原语
//
// 硬约束（全部是确定性校验，不依赖模型自觉）：
//   - active/achieved 必须挂证据节点 id（防幻觉节点）；
//   - parked 必须写 missing_prereq（否则永远不知道该等什么）；
//   - failed/pruned 必须写 reason（否则下轮唤醒只会看到一个裸状态）；
//   - 原语类型必须来自登记表（防模型自造类型绕过合成引擎）。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/db"
)

// attackTreeStates 是允许的状态迁移目标。
var attackTreeStates = map[string]bool{
	db.StateAttackProposed: true, db.StateAttackActive: true, db.StateAttackAchieved: true,
	db.StateAttackFailed: true, db.StateAttackParked: true, db.StateAttackPruned: true,
}

// warErrf 是带格式化的工具错误（actool.Errorf 不接受格式化参数）。
func warErrf(format string, args ...any) actool.Result {
	return actool.Errorf(fmt.Sprintf(format, args...))
}

// manage_attack_tree
func (t *ToolSet) manageAttackTree() actool.CoreTool {
	return t.writeExpTool("manage_attack_tree",
		"(作战)维护攻击树：把「假设 → 前置条件 → 证据 → 状态」落成图上的一等节点。"+
			"action=create 建节点（title/tier/surface/logic/hypothesis/success_criteria/kill_criteria/impact/probability/cost/risk/parent_id 可选）；"+
			"action=transition 迁移状态（node_id+state；active/achieved 必须给 evidence_ids；parked 必须给 missing_prereq；failed/pruned 必须给 reason）；"+
			"action=park 等价于 transition 到 parked；action=reopen 把 parked 拉回 active；action=prune 剪枝。"+
			"tier: crown(核心控制面)/core(业务主干)/outer(外围)。priority 由 ROI×Tier 自动折算，不需要你手填。",
		obj(map[string]any{
			"action":           str("create / transition / park / reopen / prune"),
			"node_id":          idp("攻击树节点 id（transition/park/reopen/prune 必填）"),
			"parent_id":        idp("父节点 id（create 可选；建立 enables 前置关系）"),
			"title":            str("节点标题：一条可证伪的攻击假设（create 必填）"),
			"tier":             str("crown / core / outer，默认 outer"),
			"surface":          str("management / data / internal / external / mechanism（机制假设：系统某条隐含规则或信任关系的模型，如权限判定、状态机、租户隔离、缓存键拼接）"),
			"logic":            str("AND（需全部前置）/ OR（任一前置即可），默认 OR"),
			"hypothesis":       str("假设：依据哪条事实推出这条路径"),
			"success_criteria": str("达成判据：拿到什么算成功"),
			"kill_criteria":    str("证伪判据：出现什么信号立刻放弃"),
			"impact":           intp("影响 0-10"),
			"probability":      intp("成功率 0-10"),
			"cost":             intp("成本 0-10"),
			"risk":             intp("暴露风险 0-10"),
			"state":            str("transition 的目标状态：active/achieved/failed/parked/pruned"),
			"evidence_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "证据节点 id（fact/finding/primitive）；active/achieved 必填"},
			"missing_prereq":   str("缺什么前置条件（parked 必填）"),
			"reason":           str("失败/剪枝原因（failed/pruned 必填）"),
		}, "action"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Action          string  `json:"action"`
				NodeID          int64   `json:"node_id"`
				ParentID        int64   `json:"parent_id"`
				Title           string  `json:"title"`
				Tier            string  `json:"tier"`
				Surface         string  `json:"surface"`
				Logic           string  `json:"logic"`
				Hypothesis      string  `json:"hypothesis"`
				SuccessCriteria string  `json:"success_criteria"`
				KillCriteria    string  `json:"kill_criteria"`
				Impact          float64 `json:"impact"`
				Probability     float64 `json:"probability"`
				Cost            float64 `json:"cost"`
				Risk            float64 `json:"risk"`
				State           string  `json:"state"`
				EvidenceIDs     []int64 `json:"evidence_ids"`
				MissingPrereq   string  `json:"missing_prereq"`
				Reason          string  `json:"reason"`
			}
			_ = json.Unmarshal(in, &a)
			switch strings.ToLower(strings.TrimSpace(a.Action)) {
			case "create":
				return t.createAttackNode(a.Title, a.ParentID, a.Tier, a.Surface, a.Logic,
					a.Hypothesis, a.SuccessCriteria, a.KillCriteria,
					a.Impact, a.Probability, a.Cost, a.Risk)
			case "transition":
				return t.transitionAttackNode(a.NodeID, a.State, a.EvidenceIDs, a.MissingPrereq, a.Reason)
			case "park":
				return t.transitionAttackNode(a.NodeID, db.StateAttackParked, a.EvidenceIDs, a.MissingPrereq, a.Reason)
			case "reopen":
				return t.transitionAttackNode(a.NodeID, db.StateAttackActive, a.EvidenceIDs, "", a.Reason)
			case "prune":
				return t.transitionAttackNode(a.NodeID, db.StateAttackPruned, a.EvidenceIDs, "", a.Reason)
			}
			return warErrf("action 必须是 create / transition / park / reopen / prune"), nil
		})
}

func (t *ToolSet) createAttackNode(title string, parentID int64, tier, surface, logic,
	hypothesis, success, kill string, impact, probability, cost, risk float64) (actool.Result, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return warErrf("create 需要 title：写清这条攻击假设（对哪个面 + 打什么 + 期望拿到什么）"), nil
	}
	if tier == "" {
		tier = TierOuter
	}
	tier = NormalizeTier(tier)
	if logic == "" {
		logic = "OR"
	}
	logic = strings.ToUpper(logic)
	if logic != "AND" && logic != "OR" {
		return warErrf("logic 只能是 AND 或 OR"), nil
	}
	// 四维因子缺省按中性 5 处理，再由 ROI 公式折算——总比模型手填 priority=5 强。
	for _, v := range []*float64{&impact, &probability, &cost, &risk} {
		if *v == 0 {
			*v = 5
		}
	}
	roi := IntentROI(impact, probability, cost, risk)
	priority := EffectivePriority(roi, tier)

	payload := map[string]any{
		"title":            title,
		"tier":             tier,
		"logic":            logic,
		"roi":              roi,
		"impact":           impact,
		"probability":      probability,
		"cost":             cost,
		"risk":             risk,
		"hypothesis":       strings.TrimSpace(hypothesis),
		"success_criteria": strings.TrimSpace(success),
		"kill_criteria":    strings.TrimSpace(kill),
		"created_round":    t.currentRound(),
	}
	if surface != "" {
		payload["surface"] = strings.ToLower(strings.TrimSpace(surface))
	}
	id, err := t.ts.AddNode(db.KindAttackNode, payload, priority, db.StateAttackProposed, "planner", nil)
	if err != nil {
		return warErrf("创建攻击树节点失败：%v", err), nil
	}
	if parentID > 0 {
		pn, err := t.ts.GetNode(parentID)
		if err != nil || pn == nil || pn.Kind != db.KindAttackNode {
			return warErrf("parent_id %d 不是本任务内的攻击树节点", parentID), nil
		}
		payload["parent_id"] = parentID
		_ = t.ts.MergeNodePayload(id, map[string]any{"parent_id": parentID})
		_ = t.ts.Link(parentID, db.RelEnables, id)
	}
	note := "下一步用 transition 迁到 active，并给它派 add_intent(attack_node_id=本 id)"
	if strings.EqualFold(strings.TrimSpace(surface), "mechanism") {
		note += "；机制节点：按四类边界派生探测意图（参数边界 0/负数/超长/类型混淆、身份边界 A/B/无 token/降权、状态边界 前后态/重放/并发、时间边界 过期/窗口/竞态），每条一个意图，summary 写清验证哪条机制假设"
	}
	return jsonResult(map[string]any{
		"node_id": id, "tier": tier, "roi": roi, "priority": priority,
		"state": db.StateAttackProposed,
		"note":  note,
	})
}

// currentRound 返回当前探索已推进的轮次（payload 记录用）。失败返回 0。
func (t *ToolSet) currentRound() int64 {
	if t == nil || t.ts == nil {
		return 0
	}
	var n int64
	if err := t.ts.DB().QueryRow(`SELECT round_no FROM explorations WHERE id=$1`, t.ts.ID()).Scan(&n); err != nil {
		return 0
	}
	return n
}

func (t *ToolSet) transitionAttackNode(id int64, state string, evidence []int64, missingPrereq, reason string) (actool.Result, error) {
	state = strings.ToLower(strings.TrimSpace(state))
	if !attackTreeStates[state] {
		return warErrf("state 必须是 proposed/active/achieved/failed/parked/pruned"), nil
	}
	n, err := t.ts.GetNode(id)
	if err != nil || n == nil {
		return warErrf("攻击树节点 #%d 不存在", id), nil
	}
	if n.Kind != db.KindAttackNode {
		return warErrf("#%d 是 %q 节点，不是 attack_node", id, n.Kind), nil
	}
	// 证据强校验：active/achieved 不能凭空宣称。
	if state == db.StateAttackActive || state == db.StateAttackAchieved {
		pl := decodeNodePayload(n)
		prev := intOf(pl["evidence_count"])
		if len(evidence) == 0 && prev == 0 {
			return warErrf("迁移到 %s 必须给 evidence_ids：指向已存在的 fact/finding/primitive 节点 id，"+
				"没有证据的假设只能停在 proposed", state), nil
		}
		for _, eid := range evidence {
			en, err := t.ts.GetNode(eid)
			if err != nil || en == nil {
				return warErrf("evidence_ids 里的 %d 不存在于本任务", eid), nil
			}
			if en.Kind != db.KindFact && en.Kind != db.KindFinding && en.Kind != db.KindPrimitive {
				return warErrf("evidence_ids 里的 %d 是 %q 节点：证据只能是 fact/finding/primitive", eid, en.Kind), nil
			}
		}
	}
	// parked 必须写清缺什么。
	if state == db.StateAttackParked && strings.TrimSpace(missingPrereq) == "" {
		return warErrf("迁移到 parked 必须给 missing_prereq：写清缺哪个凭据/入口/条件，" +
			"否则后续拿到情报时无法判断该不该重开这条链"), nil
	}
	// failed/pruned 必须写原因。
	if (state == db.StateAttackFailed || state == db.StateAttackPruned) && strings.TrimSpace(reason) == "" {
		return warErrf("迁移到 %s 必须给 reason：写清哪个 kill_criteria 命中了、或为什么剪枝", state), nil
	}

	patch := map[string]any{"state_changed_round": t.currentRound()}
	if len(evidence) > 0 {
		patch["evidence_ids"] = evidence
		patch["evidence_count"] = len(evidence)
	}
	if state == db.StateAttackParked {
		patch["missing_prereq"] = strings.TrimSpace(missingPrereq)
	}
	if state == db.StateAttackActive {
		patch["missing_prereq"] = ""
	}
	if reason != "" {
		patch["reason"] = strings.TrimSpace(reason)
	}
	if err := t.ts.MergeNodePayload(id, patch); err != nil {
		return warErrf("更新 payload 失败：%v", err), nil
	}
	if err := t.ts.SetNodeStateAndReason(id, state, strings.TrimSpace(missingPrereq+reason)); err != nil {
		return warErrf("更新状态失败：%v", err), nil
	}
	// 达成/证伪时把证据边连上：fact --refutes--> attack_node 表达"被证伪"，
	// finding --derived_from--> 无意义，这里只对 failed 连 refutes。
	if state == db.StateAttackFailed {
		for _, eid := range evidence {
			_ = t.ts.Link(eid, db.RelRefutes, id)
		}
	}
	return jsonResult(map[string]any{"node_id": id, "state": state, "note": "状态已更新"})
}

// register_primitive
func (t *ToolSet) registerPrimitive() actool.CoreTool {
	return t.writeExpTool("register_primitive",
		"(作战)登记能力原语：把「攥在手里的下一跳能力」沉淀成图上一等节点，进入合成池。"+
			"ptype 必须是 cred/token/ssrf/lfi/upload/infoleak/foothold/internal_net/reverse_spec/oast_callback/stored_sink/waf_bypass。"+
			"典型用法：拿到口令→cred；拿到 AK-SK/JWT/Cookie→token；js_audit/code_trace 还原出隐藏接口与签名→reverse_spec；"+
			"oast_token 已铸造并投递→oast_callback；后台工单/评论/上传等会被异步消费的入口→stored_sink。"+
			"同 task 同 ptype+target 的可用原语会合并而不是重复创建。",
		obj(map[string]any{
			"ptype":          str("原语类型（见说明）"),
			"target":         str("作用目标：域名/IP/URL/账号，便于后续匹配"),
			"summary":        str("一句话说明这条原语是什么（≤80 字）"),
			"detail":         str("细节：凭据用途、入口参数、内网可达范围等"),
			"spec":           str("可执行规范（reverse_spec 必填）：接口路径/方法/签名算法/参数模板"),
			"source_node_id": idp("来源节点 id（产出它的 fact/finding/intent）"),
		}, "ptype", "summary"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				PType        string `json:"ptype"`
				Target       string `json:"target"`
				Summary      string `json:"summary"`
				Detail       string `json:"detail"`
				Spec         string `json:"spec"`
				SourceNodeID int64  `json:"source_node_id"`
			}
			_ = json.Unmarshal(in, &a)
			pt := NormalizePrimitiveType(a.PType)
			if pt == "" {
				return warErrf("ptype %q 未登记：必须是 cred/token/ssrf/lfi/upload/infoleak/foothold/internal_net/reverse_spec/oast_callback/stored_sink/waf_bypass", a.PType), nil
			}
			summary := strings.TrimSpace(a.Summary)
			if summary == "" {
				return warErrf("summary 不能为空：一句话说清这条原语是什么"), nil
			}
			if pt == PrimReverseSpec && strings.TrimSpace(a.Spec) == "" {
				return warErrf("reverse_spec 必须给 spec：接口路径/方法/签名算法/参数模板，" +
					"没有可执行规范就不叫逆向成果。" +
					`最小示例：spec="POST /api/order/list | sign=md5(sorted(params)+ts+secret) | 参数: page,size,status | 头: x-token"`), nil
			}
			if a.SourceNodeID > 0 {
				sn, err := t.ts.GetNode(a.SourceNodeID)
				if err != nil || sn == nil {
					return warErrf("source_node_id %d 不存在于本任务", a.SourceNodeID), nil
				}
			}
			// 去重：同 ptype+target 的可用原语合并。
			if existing, ok := t.findAvailablePrimitive(pt, a.Target); ok {
				patch := map[string]any{
					"summary":         summary,
					"detail":          strings.TrimSpace(a.Detail),
					"spec":            strings.TrimSpace(a.Spec),
					"source_node_id":  a.SourceNodeID,
					"merged_at_round": t.currentRound(),
				}
				_ = t.ts.MergeNodePayload(existing, patch)
				return jsonResult(map[string]any{"node_id": existing, "merged": true,
					"note": "已有同类型同目标原语，已合并摘要与规范"})
			}
			payload := map[string]any{
				"ptype":          pt,
				"target":         strings.TrimSpace(a.Target),
				"summary":        summary,
				"detail":         strings.TrimSpace(a.Detail),
				"spec":           strings.TrimSpace(a.Spec),
				"source_node_id": a.SourceNodeID,
				"created_round":  t.currentRound(),
			}
			// 原语优先级：凭据/令牌/逆向规范最高，直接抬到 8，其余 6。
			priority := 6
			switch pt {
			case PrimCred, PrimToken, PrimReverseSpec, PrimFoothold:
				priority = 8
			}
			id, err := t.ts.AddNode(db.KindPrimitive, payload, priority, db.StatePrimitiveAvailable, "worker", nil)
			if err != nil {
				return warErrf("登记原语失败：%v", err), nil
			}
			if a.SourceNodeID > 0 {
				_ = t.ts.Link(a.SourceNodeID, db.RelAmmunition, id)
			}
			return jsonResult(map[string]any{"node_id": id, "ptype": pt, "state": db.StatePrimitiveAvailable,
				"unlock": PrimitiveUnlock(pt)})
		})
}

// findAvailablePrimitive 查找同 ptype+target 的可用原语（去重合并用）。
func (t *ToolSet) findAvailablePrimitive(ptype, target string) (int64, bool) {
	if t == nil || t.ts == nil {
		return 0, false
	}
	nodes, err := t.ts.ListByKind(db.KindPrimitive, 300)
	if err != nil {
		return 0, false
	}
	target = strings.TrimSpace(target)
	for _, n := range nodes {
		if n.State != db.StatePrimitiveAvailable {
			continue
		}
		pl := decodeNodePayload(n)
		if NormalizePrimitiveType(textOf(pl["ptype"])) != ptype {
			continue
		}
		if strings.TrimSpace(textOf(pl["target"])) != target {
			continue
		}
		return n.ID, true
	}
	return 0, false
}

// refutedRecently 判断 (asset × dimension) 是否刚刚被证伪：
// 最近 5 条同维度终态反思里，只要有一条零写回失败且资产有交集，就算证伪。
// 给了 bypass_vector 或 new_evidence_id 则放行——这两者正是"这次不一样"的凭据。
func (t *ToolSet) refutedRecently(assetIDs []int64, dimension, bypassVector string, newEvidence int64) (bool, string) {
	if t == nil || t.ts == nil || len(assetIDs) == 0 {
		return false, ""
	}
	if strings.TrimSpace(bypassVector) != "" || newEvidence > 0 {
		return false, ""
	}
	rs, err := t.ts.ReflectionsForDimension(dimension, 5)
	if err != nil || len(rs) == 0 {
		return false, ""
	}
	want := map[int64]bool{}
	for _, id := range assetIDs {
		want[id] = true
	}
	for _, r := range rs {
		if r.Success || r.WroteBack > 0 {
			continue
		}
		for _, aid := range r.AssetIDs {
			if !want[aid] {
				continue
			}
			reason := r.TerminalReason
			if reason == "" {
				reason = r.TerminalState
			}
			return true, fmt.Sprintf("#%d %s", r.IntentID, clipText(reason, 40))
		}
	}
	return false, ""
}
