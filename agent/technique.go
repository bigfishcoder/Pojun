package agent

// 技术手法库（v6.1，L5 方法创新）：把一次成功利用抽象成可迁移的单步方法。
//
// playbook 是"某目标的完整攻击链"，technique 是"跨目标可复用的单步手法"
// （jwt-alg-none、actuator-heapdump、双写 Content-Length 等）。worker 在成功
// 利用后把手法登记进图；planner 在派单前检索已有手法，避免重复发明；黑板
// 「手法」块让每个新意图都能看到本任务已经攒下的方法论。
//
// 与脚本台账（save_script/list_scripts）互补：脚本是"能跑的实现"，technique
// 是"为什么能成、什么时候能用"的知识。两者合起来构成"方法创新"的工程闭环：
// 创造 → 沉淀 → 被检索 → 被复用。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/db"
)

// registerTechnique 登记一条可迁移手法。
func (t *ToolSet) registerTechnique() actool.CoreTool {
	return t.writeExpTool("register_technique",
		"(研究)登记可迁移的技术手法：把一次成功利用抽象成「适用条件 + 步骤 + 载荷模板 + 成功信号」，供后续同类问题复用。"+
			"与 playbook 的区别：playbook 是某目标的完整链，technique 是跨目标可复用的单步方法。"+
			"只在真实成功（有 finding/fact 证据）后登记；凭空设想的方法不算。",
		obj(map[string]any{
			"name":             str("手法名（稳定短标识，如 jwt-alg-none-bypass / actuator-heapdump）"),
			"applicable_when":  str("适用条件：什么技术栈/什么前提/看到什么信号时该用"),
			"steps":            str("可执行步骤：按序写清命令/请求/参数（换目标时只改目标相关参数）"),
			"payload_template": str("可选：载荷/请求模板，占位符用 <TARGET>/<TOKEN> 等"),
			"success_signal":   str("成功信号：看到什么算成立（状态码/回显特征/数据形状）"),
			"techs":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "适用技术栈关键词（如 spring/jwt/nginx）"},
			"source_node_id":   idp("来源节点 id（产出该手法的 fact/finding，必填）"),
		}, "name", "applicable_when", "steps", "source_node_id"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Name            string          `json:"name"`
				ApplicableWhen  string          `json:"applicable_when"`
				Steps           string          `json:"steps"`
				PayloadTemplate string          `json:"payload_template"`
				SuccessSignal   string          `json:"success_signal"`
				Techs           []string        `json:"techs"`
				SourceNodeID    json.RawMessage `json:"source_node_id"`
			}
			_ = json.Unmarshal(in, &a)
			if t.ts == nil {
				return actool.Errorf("register_technique 需要任务上下文"), nil
			}
			name := strings.TrimSpace(a.Name)
			when := strings.TrimSpace(a.ApplicableWhen)
			steps := strings.TrimSpace(a.Steps)
			if name == "" || when == "" || steps == "" {
				return actool.Errorf("name / applicable_when / steps 均必填：手法必须能说清什么时候用、怎么用"), nil
			}
			source := pid(a.SourceNodeID)
			if source <= 0 {
				return actool.Errorf("source_node_id 必填：手法必须有真实成功证据（产出它的 fact/finding）"), nil
			}
			src, err := t.ts.GetNode(source)
			if err != nil || src == nil {
				return actool.Errorf(fmt.Sprintf("source_node_id %d 不存在于本任务", source)), nil
			}
			if src.Kind != db.KindFact && src.Kind != db.KindFinding {
				return actool.Errorf(fmt.Sprintf("source_node_id 必须是 fact 或 finding 节点，实际是 %q", src.Kind)), nil
			}
			payload := map[string]any{
				"name":             name,
				"applicable_when":  when,
				"steps":            steps,
				"payload_template": strings.TrimSpace(a.PayloadTemplate),
				"success_signal":   strings.TrimSpace(a.SuccessSignal),
				"techs":            a.Techs,
				"source_node_id":   source,
			}
			// 同任务同名手法合并，不重复建节点（保留最早来源，追加新证据边）。
			if existing, ok := t.findTechniqueByName(name); ok {
				_ = t.ts.MergeNodePayload(existing, payload)
				_ = t.ts.Link(source, db.RelDerivedFrom, existing)
				return jsonResult(map[string]any{
					"node_id": existing, "merged": true,
					"note": "已有同名手法，已合并最新步骤与来源证据",
				})
			}
			id, err := t.ts.AddNode(db.KindTechnique, payload, 6, "available", t.worker, nil)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("登记手法失败：%v", err)), nil
			}
			_ = t.ts.Link(source, db.RelDerivedFrom, id)
			return jsonResult(map[string]any{
				"node_id": id, "name": name,
				"note": "手法已登记：planner 的「手法」块会展示它，后续同类问题可直接复用；可再用 save_script 把步骤固化成可执行脚本。",
			})
		})
}

// findTechniqueByName 查找同名可用手法（大小写/空白归一）。
func (t *ToolSet) findTechniqueByName(name string) (int64, bool) {
	if t == nil || t.ts == nil {
		return 0, false
	}
	nodes, err := t.ts.ListByKind(db.KindTechnique, 200)
	if err != nil {
		return 0, false
	}
	want := strings.ToLower(strings.TrimSpace(name))
	for _, n := range nodes {
		pl := decodeNodePayload(n)
		if strings.ToLower(strings.TrimSpace(textOf(pl["name"]))) == want {
			return n.ID, true
		}
	}
	return 0, false
}

// searchTechniques 检索本任务已登记的可迁移手法。
func (t *ToolSet) searchTechniques() actool.CoreTool {
	return readTool("search_techniques",
		"检索本任务已登记的可迁移技术手法（name/applicable_when/steps/techs）。"+
			"派单前、换打法前、遇到熟悉的技术栈时先查——已有手法直接复用，不要重复发明。",
		obj(map[string]any{
			"query": str("关键词（可选）：匹配名称/适用条件/步骤/技术栈"),
			"tech":  str("技术栈过滤（可选，如 spring/jwt/nginx）"),
			"limit": intp("返回条数上限（默认 10，最大 30）"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Query string `json:"query"`
				Tech  string `json:"tech"`
				Limit int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			if t.ts == nil {
				return actool.Errorf("search_techniques 需要任务上下文"), nil
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 10
			}
			if limit > 30 {
				limit = 30
			}
			q := strings.ToLower(strings.TrimSpace(a.Query))
			tech := strings.ToLower(strings.TrimSpace(a.Tech))
			nodes, err := t.ts.ListByKind(db.KindTechnique, 300)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("读取手法库失败：%v", err)), nil
			}
			out := make([]map[string]any, 0, limit)
			for _, n := range nodes {
				pl := decodeNodePayload(n)
				hay := strings.ToLower(textOf(pl["name"]) + " " + textOf(pl["applicable_when"]) + " " +
					textOf(pl["steps"]) + " " + strings.Join(anyStringList(pl["techs"]), " "))
				if q != "" && !strings.Contains(hay, q) {
					continue
				}
				if tech != "" && !strings.Contains(hay, tech) {
					continue
				}
				out = append(out, map[string]any{
					"id":               n.ID,
					"name":             pl["name"],
					"applicable_when":  pl["applicable_when"],
					"steps":            pl["steps"],
					"payload_template": pl["payload_template"],
					"success_signal":   pl["success_signal"],
					"techs":            pl["techs"],
				})
				if len(out) >= limit {
					break
				}
			}
			if len(out) == 0 {
				return jsonResult(map[string]any{"techniques": []any{}, "note": "本任务还没有匹配的可迁移手法；成功利用后可 register_technique 沉淀。"})
			}
			return jsonResult(map[string]any{"techniques": out})
		})
}

// renderTechniqueBriefFromNodes 渲染黑板「手法」块：最近 3 条，name + 适用条件。
func renderTechniqueBriefFromNodes(nodes []*db.Node) []string {
	if len(nodes) == 0 {
		return nil
	}
	var out []string
	for _, n := range nodes {
		if n == nil {
			continue
		}
		pl := decodeNodePayload(n)
		name := strings.TrimSpace(textOf(pl["name"]))
		if name == "" {
			continue
		}
		line := "#" + fmt.Sprint(n.ID) + " " + name
		if when := strings.TrimSpace(textOf(pl["applicable_when"])); when != "" {
			line += "(" + clipText(when, 26) + ")"
		}
		out = append(out, line)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

// renderTechniqueBrief 从探索图读取手法库。
func renderTechniqueBrief(t *ToolSet) []string {
	if t == nil || t.ts == nil {
		return nil
	}
	nodes, err := t.ts.ListByKind(db.KindTechnique, 100)
	if err != nil {
		return nil
	}
	return renderTechniqueBriefFromNodes(nodes)
}

// anyStringList 把 payload 里的字符串数组归一。
func anyStringList(v any) []string {
	switch xs := v.(type) {
	case []any:
		out := make([]string, 0, len(xs))
		for _, x := range xs {
			if s, ok := x.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return xs
	}
	return nil
}
