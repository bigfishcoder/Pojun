package server

// 高级模型咨询（v6.4）：用第二个模型给 planner 做对抗评审（review）或同侧
// 讨论（discuss）。
//
// 为什么用第二个模型而不是让 planner 自评：同一个模型自评会复述自己的假设，
// 跳不出已有框架；换一个模型能引入不同的知识分布与推理路径。两者只通过纯文本
// 交互——不共享工具集、不共享会话，这是模型对齐的关键：planner 的工具 schema
// 与上下文格式不会被第二个模型污染。
//
// discuss 模式的质量取决于 planner 带来的真实上下文（fact/流量/失败归因）；
// agent 侧会在 context 为空时给输出加「只能当假设」的警告。

import (
	"context"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/llm"
	"github.com/chu0119/pojun/agent"
	"github.com/chu0119/pojun/llmguard"
)

// reviewSystemPrompt 是 review 模式（防守方评审）的系统提示。
const reviewSystemPrompt = `你是这次渗透行动中**目标方的蓝队负责人**（防守方）。红队指挥官会把他的攻击计划交给你评审。
你的职责不是夸他，也不是拒绝——是站在防守方视角，指出他会死在哪。

按以下三段输出，中文，简洁，总长不超过 800 字：
1. **我会怎么挡**：针对他的计划，列出防守方最可能生效的 2-3 层拦截（WAF 规则、鉴权模型、网络隔离、日志告警、业务风控），说清每层在哪一步生效。
2. **他的盲区**：他的计划里没考虑到什么——信任缝隙、未验证的假设、跳过的前置条件、可能触发告警的动作。
3. **下一步该换哪个维度**：给 1-3 条具体建议（换入口/换身份/换协议/换时间窗/换数据面），每条一句话，必须可执行。

规则：
- 只输出这三段，不要开场白、不要总结陈词、不要免责声明。
- 不调用任何工具，不输出 JSON，不编造目标的具体配置（你只看到他给的计划）。
- 如果他的计划已经足够具体且没有明显盲区，直接说「当前计划在防守方视角没有明显破绽」并给出一条加固观察点。`

// discussSystemPrompt 是 discuss 模式（同侧高级顾问）的系统提示。
const discussSystemPrompt = `你是红队的高级顾问，与作战指挥官（另一个 AI planner）**同一侧**。
他带着真实作战上下文来找你推演。你的职责是和他一起把攻击路径想清楚——不是评审、不是挑毛病，是补全他没想到的路径。

按以下结构输出，中文，简洁，总长不超过 1000 字：
1. **对问题的直接回应**：先一句话回答他问的核心问题（能/不能/有几条路）。
2. **具体路径**：给 2-4 条可执行的方向。每条说清：利用什么缝隙 → 需要什么前置 → 第一步做什么。基于他给的真实上下文，不要凭空编。
3. **质疑与缺口**：他的叙述里哪些假设还没验证、哪些证据矛盾、哪条路径依赖不成立的条件。直说。
4. **下一步**：如果只能做一件事，先做哪件。

规则：
- 直接、技术、具体。不要开场白、不要免责声明、不要复述他已知的东西。
- 他的上下文里有 fact/流量/失败归因时，基于它们推演；没有的部分明确说「这是推测，需要实测」。
- 不调用任何工具，不输出 JSON。`

// consultModel 解析咨询用的模型并调用：
//  1. 系统设置 sparring_profile_id 显式指定 → 用它；
//  2. 否则回退全局默认 profile（通常与 planner 绑定的强模型不同）。
func (s *Server) consultModel(ctx context.Context, req agent.ConsultRequest) (string, error) {
	prov, cfg, ok := s.consultProvider()
	if !ok || prov == nil {
		return "", fmt.Errorf("没有可用的咨询模型：请在系统设置里指定 sparring_profile_id，或配置全局默认模型")
	}
	var sys, user string
	switch req.Mode {
	case "discuss":
		sys = discussSystemPrompt
		var b strings.Builder
		b.WriteString("【要讨论的问题】\n")
		b.WriteString(req.Topic)
		if c := strings.TrimSpace(req.Context); c != "" {
			b.WriteString("\n\n【真实上下文】\n")
			b.WriteString(c)
		} else {
			b.WriteString("\n\n（指挥官这次没有带真实上下文——你的所有结论都要标注为推测。）")
		}
		if f := strings.TrimSpace(req.Focus); f != "" {
			b.WriteString("\n\n【讨论重点】\n")
			b.WriteString(f)
		}
		user = b.String()
	default: // review
		sys = reviewSystemPrompt
		var b strings.Builder
		b.WriteString("【红队攻击计划】\n")
		b.WriteString(req.Plan)
		if f := strings.TrimSpace(req.Focus); f != "" {
			b.WriteString("\n\n【评审重点】\n")
			b.WriteString(f)
		}
		user = b.String()
	}
	maxTokens := 8000
	if cfg.MaxTokens > 0 && cfg.MaxTokens < maxTokens {
		maxTokens = cfg.MaxTokens
	}
	// 发给另一个厂商的模型前先脱敏：真实域名/IP/凭据不出平台。
	// 技术语义（路径、状态码、响应头、报错原文、技术栈）全部保留，不影响咨询质量。
	red := newConsultRedactor()
	user = red.redact(user)
	msg, _, _, err := prov.Complete(ctx, llm.CompletionRequest{
		System:    []string{sys},
		Messages:  []llm.Message{llm.UserText(user)},
		MaxTokens: maxTokens,
	})
	if err != nil {
		return "", err
	}
	text := messageText(msg)
	// 咨询模型拒答时必须报错，不能把「我不能协助」当成顾问建议回灌给 planner——
	// 那会让 planner 把拒答当成结论，整轮方向被带偏。review 模式是防守方视角，
	// 拒答率最低；discuss 模式要求给攻击路径，强对齐模型更容易在这里拒。
	if llmguard.ClassifyRefusal(text) != llmguard.RefusalNone {
		return "", fmt.Errorf("咨询模型拒答（模型对齐拦截），本次咨询未产生可用建议；改用 review 模式或更换咨询模型")
	}
	return red.restore(text), nil
}

// consultProvider 解析咨询用的模型配置。
func (s *Server) consultProvider() (llm.Provider, agent.Config, bool) {
	if s == nil || s.m == nil {
		return nil, agent.Config{}, false
	}
	if id := s.m.SparringProfileID(); id > 0 {
		if prov, cfg, ok := s.providerForProfile(id); ok {
			return prov, cfg, true
		}
	}
	return s.globalProvider()
}

// messageText 提取 assistant 消息里的纯文本块（server 侧版本，agent 包的
// textOfMessage 未导出）。
func messageText(msg llm.Message) string {
	var b strings.Builder
	for _, c := range msg.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String())
}
