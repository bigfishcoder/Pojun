package agent

// 目标反证（v6.1，L1 认知突破）：planner 的第三个合法出口。
//
// 在此之前 planner 只有两条路：prove_goal（证明达成）或继续派意图（烧 token）。
// 当目标本身写错了（判据与系统事实冲突、目标在当前授权/技术条件下不可达成）时，
// 模型只能在「无限派意图」和「用 goal_met 谎称边际收益耗尽」之间二选一——
// 前者烧预算，后者污染交付。
//
// v6.2 起分工收紧：技术不可达（路径穷尽、判据与事实冲突）由 abandon_goal 自主
// 裁决，不再推给人类；challenge_goal 只用于「必须人类提供外部资源才能继续」的
// 场景——缺工具、缺钓鱼站/XSS 接收平台/C2/回调服务器、缺白名单 IP/账号/授权、
// 目标判据需要人类确认业务语义。它不擅自改目标——裁决权仍在人手里，只是把
// "沉默地卡死"变成"显式地请示"。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/db"
)

// challengeGoal 提交目标反证。
func (t *ToolSet) challengeGoal() actool.CoreTool {
	return t.writeExpTool("challenge_goal",
		"(作战)目标反证：只在**需要人类提供外部资源**时使用——缺工具/需安装授权、缺外部基础设施（钓鱼站、XSS 接收平台、C2、回调服务器）、缺访问资源（白名单 IP、账号、凭据）、目标判据需要人类确认业务语义。"+
			"技术路径穷尽、目标在当前授权/技术条件下不可达成，用 abandon_goal 自己裁决，不要推给人类。"+
			"提交后目标打上「存疑」标记，planner 不再为它派意图，直到人类提供资源或修改/删除目标。"+
			"硬门槛：至少 1 条证据节点（fact/finding/已 failed|pruned 的攻击树节点）+ 已穷尽路径清单；只在 ≥3 条不同方向已证伪后使用。",
		obj(map[string]any{
			"goal_id": idp("目标节点 id"),
			"reason":  str("为什么目标定义有问题：与哪条证据冲突、为什么现有路径不可能达成"),
			"evidence_ids": map[string]any{
				"type": "array", "items": map[string]any{"type": "integer"},
				"description": "反证证据节点 id（fact/finding，或状态为 failed/pruned 的攻击树节点），至少 1 条",
			},
			"exhausted_paths":   str("已穷尽的路径清单：试过哪些方向、各自如何失败（引用 fact/意图 id），证明不是没试而是试完了"),
			"proposed_revision": str("可选：建议的目标修正文本（人类可直接采纳）"),
		}, "goal_id", "reason", "evidence_ids"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				GoalID           json.RawMessage   `json:"goal_id"`
				Reason           string            `json:"reason"`
				EvidenceIDs      []json.RawMessage `json:"evidence_ids"`
				ExhaustedPaths   string            `json:"exhausted_paths"`
				ProposedRevision string            `json:"proposed_revision"`
			}
			_ = json.Unmarshal(in, &a)
			if t.ts == nil {
				return actool.Errorf("challenge_goal 需要任务上下文"), nil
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
				return actool.Errorf("evidence_ids 至少 1 条：反证必须挂证据（fact/finding/failed|pruned 攻击树节点），不能只凭判断"), nil
			}
			goalNode, err := t.ts.GetNode(goal)
			if err != nil || goalNode == nil || goalNode.Kind != db.KindGoal {
				return actool.Errorf("goal_id 必须是本任务的目标节点（关联任务目标只读）"), nil
			}
			if goalNode.State == "met" {
				return actool.Errorf(fmt.Sprintf("目标 #%d 已达成，不能反证；若认为达成证据有误，请把反驳写成 fact 并指出具体证据节点", goal)), nil
			}
			// 同一目标只接受一次反证：重复提交只会刷屏，不会带来新信息。
			var gp map[string]any
			_ = json.Unmarshal(goalNode.Payload, &gp)
			if _, ok := gp["challenge"]; ok {
				return actool.Errorf(fmt.Sprintf("目标 #%d 已提交过反证（等待人类裁决）；不要重复提交，把新证据写成 fact 即可", goal)), nil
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
						return actool.Errorf(fmt.Sprintf("evidence_ids 里的攻击树节点 #%d 状态是 %q：只有 failed/pruned（已证伪/已剪枝）的节点能作为目标反证证据", id, n.State)), nil
					}
				default:
					return actool.Errorf(fmt.Sprintf("evidence_ids 里的 #%d 是 %q 节点：证据只能是 fact/finding 或 failed|pruned 的攻击树节点", id, n.Kind)), nil
				}
			}
			challenge := map[string]any{
				"reason":            reason,
				"evidence_ids":      ev,
				"exhausted_paths":   strings.TrimSpace(a.ExhaustedPaths),
				"proposed_revision": strings.TrimSpace(a.ProposedRevision),
			}
			if err := t.ts.MergeGoalPayload(goal, map[string]any{"challenge": challenge}); err != nil {
				return actool.Errorf(fmt.Sprintf("写入目标反证失败：%v", err)), nil
			}
			for _, id := range ev {
				_ = t.ts.Link(id, db.RelChallenges, goal)
			}
			return jsonResult(map[string]any{
				"goal_id": goal,
				"state":   "challenged",
				"note": "反证已提交：目标打上「存疑」标记，planner 不再为它派意图；人类可在总览修改/删除目标，或补充新证据后继续。" +
					"其他未反证目标照常推进。",
			})
		})
}

// goalChallenged 判断目标节点 payload 是否已有反证（黑板/硬底线共用）。
func goalChallenged(payload []byte) (reason string, ok bool) {
	if len(payload) == 0 {
		return "", false
	}
	var p map[string]any
	if json.Unmarshal(payload, &p) != nil {
		return "", false
	}
	ch, _ := p["challenge"].(map[string]any)
	if ch == nil {
		return "", false
	}
	return strings.TrimSpace(textOf(ch["reason"])), true
}

// formatGoalChallengeLine 渲染黑板里的目标存疑后缀（空串=无）。
func formatGoalChallengeLine(payload []byte, cap int) string {
	reason, ok := goalChallenged(payload)
	if !ok {
		return ""
	}
	if cap <= 0 {
		cap = 40
	}
	return " ⚠存疑:" + clipText(reason, cap)
}
