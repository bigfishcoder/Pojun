package agent

import (
	"context"
	"iter"

	"github.com/Autumn-27/norma/llm"
)

// MergeAnonToolStarts 抑制非标准上游在工具参数流里重复下发的「无 ID tool_use_start」。
//
// 背景（任务 2，2026-12-09 实测）：OpenAI 兼容中转在长参数（几百行 python heredoc）
// 或响应被 max_tokens 截断时，会把同一条 tool call 的 arguments 切成 N 个 chunk，
// 每个 chunk 都带 function.name（但无 id），且 index 递增。norma 的 openai 适配器
// 按 index 去重 start，于是每个 chunk 都变成一次 SEToolUseStart；harness 每遇到
// start 就把「已累积的参数」当完整工具执行一次——而它的 jsonValid 对纯文本
// （depth==0 且不在字符串里）返回 true，于是一条 Bash 命令被拆成 134 次独立执行，
// 全部报 invalid JSON，规划轮 15 分钟墙钟被碎片风暴烧光。
//
// 合并规则：已有活跃工具时，再来一个 ToolID 为空（或与当前工具 ID 相同）的 start，
// 视为同一工具的「参数续片」直接丢弃。标准实现（OpenAI 首 chunk 带 id、Anthropic
// content_block_start 带 id）的并行工具调用不受影响。
func MergeAnonToolStarts(p llm.Provider) llm.Provider {
	if p == nil {
		return p
	}
	if _, ok := p.(*anonToolStartMerger); ok {
		return p
	}
	return &anonToolStartMerger{inner: p}
}

type anonToolStartMerger struct {
	inner llm.Provider
}

func (m *anonToolStartMerger) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return m.inner.Complete(ctx, req)
}

func (m *anonToolStartMerger) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		var active bool
		var curID string
		for ev, err := range m.inner.Stream(ctx, req) {
			if err != nil {
				yield(ev, err)
				return
			}
			switch ev.Type {
			case llm.SEToolUseStart:
				if active && (ev.ToolID == "" || (curID != "" && ev.ToolID == curID)) {
					// 同一工具的参数续片：丢弃重复 start，让后续 input_json 继续
					// 累积到当前工具上。
					continue
				}
				active, curID = true, ev.ToolID
			case llm.SEMessageDelta, llm.SEMessageStop:
				active, curID = false, ""
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}
