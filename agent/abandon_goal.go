package agent

// 目标自主裁决（v6.2）：planner 的第四个出口。
//
// challenge_goal 把「目标可能定义错了」交给人类裁决，但「技术路径穷尽、目标在当前
// 授权/技术条件下不可达成」这类判断 planner 自己就能下——推给人类只会让任务停在
// 存疑状态等一个不必要的回复。abandon_goal 让 planner 自主把目标标记为 abandoned：
// 写证据 + 理由 + 已穷尽路径，任务继续推进其他目标，收尾时该目标不计入未达成。
//
// 与 challenge_goal 的分工：
//   - abandon_goal：技术不可达（路径穷尽、判据与事实冲突）→ planner 自己裁决。
//   - challenge_goal：缺人类资源（工具、钓鱼站、XSS 接收平台、白名单 IP、账号、
//     授权、回调服务器）→ 必须人类配合才能继续。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/db"
)

// abandonGoal 自主裁决目标不可达成。
func (t *ToolSet) abandonGoal() actool.CoreTool {
	return t.writeExpTool("abandon_goal",
		"(作战)目标自主裁决：技术路径已穷尽、目标在当前授权/技术条件下不可达成时，自己把目标标记为 abandoned。"+
			"写清理由、证据与已穷尽路径；任务继续推进其他目标，收尾时该目标不计入未达成。"+
			"只在 ≥3 条不同方向已证伪后使用。缺工具/缺外部基础设施（钓鱼站、XSS 接收平台、白名单 IP、账号、授权）时改用 challenge_goal 请人类配合。",
		obj(map[string]any{
			"goal_id": idp("目标节点 id"),
			"reason":  str("为什么目标不可达成：与哪条证据冲突、为什么现有路径不可能达成"),
			"evidence_ids": map[string]any{
				"type": "array", "items": map[string]any{"type": "integer"},
				"description": "裁决证据节点 id（fact/finding，或状态为 failed/pruned 的攻击树节点），至少 1 条",
			},
			"exhausted_paths": str("已穷尽的路径清单：试过哪些方向、各自如何失败（引用 fact/意图 id），证明不是没试而是试完了"),
		}, "goal_id", "reason", "evidence_ids"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				GoalID         json.RawMessage   `json:"goal_id"`
				Reason         string            `json:"reason"`
				EvidenceIDs    []json.RawMessage `json:"evidence_ids"`
				ExhaustedPaths string            `json:"exhausted_paths"`
			}
			_ = json.Unmarshal(in, &a)
			if t.ts == nil {
				return actool.Errorf("abandon_goal 需要任务上下文"), nil
			}
			goal := pid(a.GoalID)
			if goal <= 0 {
				return actool.Errorf("goal_id 必填"), nil
			}
			reason := strings.TrimSpace(a.Reason)
			if reason == "" {
				return actool.Errorf("reason 必填：写清目标与哪条证据冲突、为什么现有路径不可能达成"), nil
			}
			ev := pidList(a.EvidenceIDs)
			if len(ev) == 0 {
				return actool.Errorf("evidence_ids 至少 1 条：裁决必须挂证据（fact/finding/failed|pruned 攻击树节点），不能只凭判断"), nil
			}
			goalNode, err := t.ts.GetNode(goal)
			if err != nil || goalNode == nil || goalNode.Kind != db.KindGoal {
				return actool.Errorf("goal_id 必须是本任务的目标节点（关联任务目标只读）"), nil
			}
			if goalNode.State == "met" {
				return actool.Errorf(fmt.Sprintf("目标 #%d 已达成，不能裁决为不可达成；若认为达成证据有误，请把反驳写成 fact 并指出具体证据节点", goal)), nil
			}
			if goalNode.State == "abandoned" {
				return actool.Errorf(fmt.Sprintf("目标 #%d 已被裁决为不可达成；不要重复提交，把新证据写成 fact 即可", goal)), nil
			}
			// 证据校验：fact/finding 直接可用；攻击树节点必须是已证伪/已剪枝的终态。
			for _, id := range ev {
				n, err := t.ts.GetNode(id)
				if err != nil || n == nil {
					return actool.Errorf(fmt.Sprintf("evidence_ids 里的 %d 不存在于本任务", id)), nil
				}
				switch n.Kind {
				case db.KindFact, db.KindFinding:
					// ok
				case db.KindAttackNode:
					if n.State != db.StateAttackFailed && n.State != db.StateAttackPruned {
						return actool.Errorf(fmt.Sprintf("evidence_ids 里的攻击树节点 #%d 状态是 %q：只有 failed/pruned（已证伪/已剪枝）的节点能作为裁决证据", id, n.State)), nil
					}
				default:
					return actool.Errorf(fmt.Sprintf("evidence_ids 里的 #%d 是 %q 节点：证据只能是 fact/finding 或 failed|pruned 的攻击树节点", id, n.Kind)), nil
				}
			}
			abandon := map[string]any{
				"reason":          reason,
				"evidence_ids":    ev,
				"exhausted_paths": strings.TrimSpace(a.ExhaustedPaths),
			}
			if err := t.ts.MergeGoalPayload(goal, map[string]any{"abandon": abandon}); err != nil {
				return actool.Errorf(fmt.Sprintf("写入目标裁决失败：%v", err)), nil
			}
			if err := t.ts.SetNodeStateAndReason(goal, "abandoned", reason); err != nil {
				return actool.Errorf(fmt.Sprintf("标记目标 abandoned 失败：%v", err)), nil
			}
			for _, id := range ev {
				_ = t.ts.Link(id, db.RelRefutes, goal)
			}
			return jsonResult(map[string]any{
				"goal_id": goal,
				"state":   "abandoned",
				"note": "目标已由 planner 自主裁决为不可达成：收尾时不计入未达成，任务继续推进其他目标。" +
					"人类可在总览查看裁决理由与证据；若后续拿到新资源（工具/白名单 IP/账号），修改目标即可复活重跑。",
			})
		})
}

// goalAbandoned 判断目标 payload 是否已有自主裁决（黑板/收尾共用）。
func goalAbandoned(payload []byte) (reason string, ok bool) {
	if len(payload) == 0 {
		return "", false
	}
	var p map[string]any
	if json.Unmarshal(payload, &p) != nil {
		return "", false
	}
	ab, _ := p["abandon"].(map[string]any)
	if ab == nil {
		return "", false
	}
	return strings.TrimSpace(textOf(ab["reason"])), true
}
