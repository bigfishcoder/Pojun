package agent

// 高级模型咨询（v6.4）：planner 的「讨论伙伴」与「对抗评审」二合一。
//
// 两种模式：
//   - review：防守方视角评审——「我会在哪一层拦你、你漏了哪个信任缝隙」。
//     适合派单前自检、连续失败、WAF 全拦时。
//   - discuss：同侧高级顾问——和 planner 一起推演攻击路径、质疑假设、补利用链。
//     适合卡住时、重大决策前、需要跳出当前框架时。
//
// 关键约束：讨论必须锚定真实证据（fact/流量/失败归因）。没有真实上下文的讨论
// 会让两个模型互相附和、一起幻觉——工具在 context 为空时会明确警告。
//
// 模型对齐：咨询模型由 server 侧注入（独立 profile），只接收纯文本、只返回纯文本，
// 不共享工具集、不共享会话，避免两个模型在工具 schema 或上下文格式上互相污染。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// ConsultRequest 是交给高级模型的咨询请求。
type ConsultRequest struct {
	// Mode 是咨询模式：review（防守方评审）或 discuss（同侧讨论）。
	Mode string `json:"mode"`
	// Plan 是 review 模式要评审的攻击计划。
	Plan string `json:"plan"`
	// Topic 是 discuss 模式要讨论的主题/问题。
	Topic string `json:"topic"`
	// Context 是 discuss 模式的真实上下文：当前 fact、流量片段、失败归因、已试过什么。
	Context string `json:"context"`
	// Focus 是可选的咨询重点（如 "WAF 绕过" / "内网横向" / "业务逻辑"）。
	Focus string `json:"focus"`
}

// ConsultFunc 由 server 注入：调用第二个模型做评审或讨论。
// nil = 未配置咨询模型，工具返回可操作提示。
type ConsultFunc func(ctx context.Context, req ConsultRequest) (string, error)

// consultModelTool 高级模型咨询：review 评审 / discuss 讨论。
func (t *ToolSet) consultModelTool() actool.CoreTool {
	return readTool(
		"consult_model",
		"(作战)高级模型咨询：把当前计划或难题交给第二个模型，两种模式——"+
			"review=防守方视角评审（我会在哪层拦你、你漏了什么）；"+
			"discuss=同侧高级顾问一起推演（给具体路径、质疑假设、补利用链）。"+
			"适合卡住、连续失败、重大决策前。**discuss 必须带真实上下文**（fact/流量/失败归因），否则两个模型会一起编。"+
			"它只咨询、不执行、不产生证据——结论要转成具体意图或 fact 才算落地。",
		obj(map[string]any{
			"mode": map[string]any{
				"type": "string", "enum": []string{"review", "discuss"},
				"description": "review=防守方评审（默认）；discuss=同侧讨论",
			},
			"plan":    str("review 模式必填：要评审的攻击计划（目标、入口、手法、已试过什么）"),
			"topic":   str("discuss 模式必填：要讨论的问题，如「管理面被 IP 白名单锁死，还有哪些路径」「这个响应结构能不能拼成链」"),
			"context": str("discuss 模式强烈建议填：真实上下文——相关 fact id/摘要、流量片段、失败归因、已试过什么。空着讨论会空转"),
			"focus":   str("可选：咨询重点，如「WAF 绕过」「内网横向」「业务逻辑」「后渗透持久化」"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a ConsultRequest
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("参数解析失败"), nil
			}
			a.Mode = strings.ToLower(strings.TrimSpace(a.Mode))
			if a.Mode == "" {
				a.Mode = "review"
			}
			if a.Mode != "review" && a.Mode != "discuss" {
				return actool.Errorf("mode 只能是 review 或 discuss"), nil
			}
			a.Plan = strings.TrimSpace(a.Plan)
			a.Topic = strings.TrimSpace(a.Topic)
			a.Context = strings.TrimSpace(a.Context)
			a.Focus = strings.TrimSpace(a.Focus)
			if a.Mode == "review" && a.Plan == "" {
				return actool.Errorf("review 模式 plan 必填：写清目标、当前入口、打算用的手法、已试过什么"), nil
			}
			if a.Mode == "discuss" && a.Topic == "" {
				return actool.Errorf("discuss 模式 topic 必填：写清要讨论的问题"), nil
			}
			if t.consultModel == nil {
				return actool.Errorf("高级模型咨询未配置：需要在系统设置里指定一个 LLM profile（sparring_profile_id），或配置全局默认模型"), nil
			}
			out, err := t.consultModel(ctx, a)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("咨询模型调用失败：%v", err)), nil
			}
			if strings.TrimSpace(out) == "" {
				return actool.Errorf("咨询模型返回为空，稍后重试或换一个 focus"), nil
			}
			// discuss 模式没有真实上下文时，明确警告：结论只能当假设，不能当证据。
			if a.Mode == "discuss" && a.Context == "" {
				out = "⚠️ 本次讨论没有提供真实上下文（fact/流量/失败归因），以下结论只能当假设，落地前必须用实测验证。\n\n" + out
			}
			return actool.Text(out), nil
		})
}
