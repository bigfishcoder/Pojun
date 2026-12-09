package agent

import (
	"context"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// eventSeqProvider 回放固定事件序列，用于验证 provider 装饰器。
type eventSeqProvider struct {
	events []llm.StreamEvent
}

func (p eventSeqProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for _, ev := range p.events {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func (p eventSeqProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, nil
}

func drainEvents(t *testing.T, p llm.Provider) []llm.StreamEvent {
	t.Helper()
	var out []llm.StreamEvent
	for ev, err := range p.Stream(context.Background(), llm.CompletionRequest{}) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out = append(out, ev)
	}
	return out
}

// 碎片场景：同一条 Bash 调用的参数被切成 3 片，每片前都重发一次无 ID 的 start。
// 合并后必须只剩 1 个 start，3 个 input_json 全部保留。
func TestMergeAnonToolStartsCollapsesFragmentStarts(t *testing.T) {
	inner := eventSeqProvider{events: []llm.StreamEvent{
		{Type: llm.SEToolUseStart, ToolID: "call_1", ToolName: "Bash"},
		{Type: llm.SEToolInputJSON, Text: `{"command":"cd /app/data`},
		{Type: llm.SEToolUseStart, ToolName: "Bash"},
		{Type: llm.SEToolInputJSON, Text: `/tasks/2 &&`},
		{Type: llm.SEToolUseStart, ToolName: "Bash"},
		{Type: llm.SEToolInputJSON, Text: ` python3 - <<'EOF' ..."}`},
		{Type: llm.SEMessageDelta, StopReason: "tool_use"},
		{Type: llm.SEMessageStop},
	}}
	out := drainEvents(t, MergeAnonToolStarts(inner))
	starts, inputs := 0, 0
	for _, ev := range out {
		switch ev.Type {
		case llm.SEToolUseStart:
			starts++
		case llm.SEToolInputJSON:
			inputs++
		}
	}
	if starts != 1 {
		t.Fatalf("tool_use_start = %d, want 1（续片必须被合并）", starts)
	}
	if inputs != 3 {
		t.Fatalf("tool_input_delta = %d, want 3（参数分片必须全部保留）", inputs)
	}
}

// 正常单工具：只有一个带 ID 的 start，装饰器不得改变事件数。
func TestMergeAnonToolStartsKeepsNormalSingleTool(t *testing.T) {
	inner := eventSeqProvider{events: []llm.StreamEvent{
		{Type: llm.SEToolUseStart, ToolID: "call_a", ToolName: "Bash"},
		{Type: llm.SEToolInputJSON, Text: `{"command":"id"}`},
		{Type: llm.SEMessageDelta, StopReason: "tool_use"},
		{Type: llm.SEMessageStop},
	}}
	out := drainEvents(t, MergeAnonToolStarts(inner))
	if len(out) != len(inner.events) {
		t.Fatalf("events = %d, want %d（正常流不得被改写）", len(out), len(inner.events))
	}
}

// 真实并行工具调用：两个不同的带 ID start，都必须保留。
func TestMergeAnonToolStartsKeepsParallelTools(t *testing.T) {
	inner := eventSeqProvider{events: []llm.StreamEvent{
		{Type: llm.SEToolUseStart, ToolID: "call_a", ToolName: "Bash"},
		{Type: llm.SEToolInputJSON, Text: `{"command":"id"}`},
		{Type: llm.SEToolUseStart, ToolID: "call_b", ToolName: "list_assets"},
		{Type: llm.SEToolInputJSON, Text: `{"dsl":"port==80"}`},
		{Type: llm.SEMessageDelta, StopReason: "tool_use"},
		{Type: llm.SEMessageStop},
	}}
	out := drainEvents(t, MergeAnonToolStarts(inner))
	starts := 0
	for _, ev := range out {
		if ev.Type == llm.SEToolUseStart {
			starts++
		}
	}
	if starts != 2 {
		t.Fatalf("tool_use_start = %d, want 2（并行工具调用不得被吞）", starts)
	}
}
