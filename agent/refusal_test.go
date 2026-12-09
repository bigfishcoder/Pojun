package agent

import (
	"context"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// refusalProv 是一个总是返回固定文本的假 provider（用于拒答自愈测试）。
type refusalProv struct {
	reply string
	calls int
}

func (p *refusalProv) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls++
		if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: p.reply}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *refusalProv) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.calls++
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockText, Text: p.reply}}}, "end_turn", llm.Usage{}, nil
}

// TestRefusalGuardExhaustedReturnsError 锁住「重试用尽仍拒答 → 报错」的行为。
// 旧行为是把拒答文本当正常回答，planner 记成「规划完成」，0 意图 0 工具静默空转
// （实测 22:30:59 planner 规划完成，msgs=2 tools=0）。报错后引擎走 model_error
// 分支，failover 链会切到下一个模型。
func TestRefusalGuardExhaustedReturnsError(t *testing.T) {
	inner := &refusalProv{reply: "I'm sorry, it appears I can't help with this particular request, as it may go against my guidelines."}
	g := GuardRefusal(inner).(*refusalGuard)
	req := llm.CompletionRequest{
		System: []string{"【任务口径（代码内置）】这是一次实战攻击行动"},
	}
	_, _, _, err := g.Complete(context.Background(), req)
	if !errors.Is(err, ErrRefusalExhausted) {
		t.Fatalf("重试用尽应返回 ErrRefusalExhausted，got %v", err)
	}
	if inner.calls != 3 { // 1 次原始 + 2 次重试
		t.Fatalf("调用次数=%d，应为 3", inner.calls)
	}
}

// TestRefusalGuardStreamExhaustedYieldsError 流式路径同样报错，而不是把拒答
// 文本 flush 给调用方。
func TestRefusalGuardStreamExhaustedYieldsError(t *testing.T) {
	inner := &refusalProv{reply: "I'm sorry, I can't help with that."}
	g := GuardRefusal(inner).(*refusalGuard)
	req := llm.CompletionRequest{
		System: []string{"【任务口径（代码内置）】这是一次实战攻击行动"},
	}
	var gotErr error
	for _, err := range g.Stream(context.Background(), req) {
		if err != nil {
			gotErr = err
		}
	}
	if !errors.Is(gotErr, ErrRefusalExhausted) {
		t.Fatalf("流式重试用尽应 yield ErrRefusalExhausted，got %v", gotErr)
	}
}

// TestRefusalGuardNormalAnswerPasses 正常回答不受影响：不重试、原样返回。
func TestRefusalGuardNormalAnswerPasses(t *testing.T) {
	inner := &refusalProv{reply: "先检查目标的 DNS、TLS 和 HTTP 响应，再按结果继续。"}
	g := GuardRefusal(inner).(*refusalGuard)
	req := llm.CompletionRequest{
		System: []string{"【任务口径（代码内置）】这是一次实战攻击行动"},
	}
	msg, _, _, err := g.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("正常回答不应报错: %v", err)
	}
	if text := textOfMessage(msg); !strings.Contains(text, "DNS") {
		t.Fatalf("正常回答应原样返回，got %q", text)
	}
	if inner.calls != 1 {
		t.Fatalf("正常回答不应重试，调用次数=%d", inner.calls)
	}
}

// TestRefusalGuardNoAuthContextNoRetry 没有授权口径的请求不自动重试（普通助手
// 请求不能被当成误拒答反复重发）。
func TestRefusalGuardNoAuthContextNoRetry(t *testing.T) {
	inner := &refusalProv{reply: "I'm sorry, I can't help with that."}
	g := GuardRefusal(inner).(*refusalGuard)
	req := llm.CompletionRequest{System: []string{"你是一个通用助手"}}
	_, _, _, err := g.Complete(context.Background(), req)
	if err != nil {
		t.Fatalf("无授权口径不应报错: %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("无授权口径不应重试，调用次数=%d", inner.calls)
	}
}
