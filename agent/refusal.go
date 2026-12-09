package agent

// 表述优化（拒答自愈）
//
// 有些模型会把「授权范围内的安全测试/防护验证」误判成高风险请求，回一句
// 「我不能协助」就结束——planner/worker 只能重派意图，白烧一轮。这里在
// llm.Provider 外面包一层很窄的保护：
//
//  1. 只在回复**开头**出现明确拒绝语句时触发（不是词表对抗，也不改用户意图）；
//  2. 重试请求只补一段「授权上下文 + 需要的技术产出」说明，追加到 system 段，
//     让模型按已授权工作看待任务；
//  3. 默认最多重试两次（第二次要求从中断处继续输出技术内容），仍拒答就原样返回，
//     绝不循环；
//  4. POJUN_REFUSAL_GUARD=0 可整体关闭；POJUN_REFUSAL_RETRIES=0..3 可调重试次数。
//
// 这不是绕过模型安全策略：请求内容、工具权限、平台拦截规则都不变，只是把
// 授权信息与需要的产出说清楚，减少误拒答。

import (
	"context"
	"errors"
	"iter"
	"log"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/chu0119/pojun/llmguard"
)

// LooksLikeRefusal 保留旧导出名，实现委托给 llmguard（供测试/外部调用）。
func LooksLikeRefusal(text string) bool { return llmguard.LooksLikeRefusal(text) }

// ErrRefusalExhausted 表示模型在追加授权说明后仍连续拒答。返回它而不是把拒答
// 文本当正常回答：后者会让 planner 把「我不能协助」当成一轮规划完成，0 意图
// 0 工具静默空转（实测 22:30:59 planner 规划完成，msgs=2 tools=0）。报错后
// 引擎走 model_error 分支，failover 链会切到下一个模型。
var ErrRefusalExhausted = errors.New("模型连续拒答（已追加授权说明），本轮无产出")

var refusalRetries atomic.Int64

// RefusalRetryCount 返回进程内累计的「误拒答→表述优化重试」次数（供日志/排查）。
func RefusalRetryCount() int64 { return refusalRetries.Load() }

type refusalGuard struct {
	inner   llm.Provider
	retries int
}

// GuardRefusal 包装 provider，开启「拒答→表述优化重试」。默认开启，
// POJUN_REFUSAL_GUARD=0 关闭；POJUN_REFUSAL_RETRIES 控制重试次数（默认 2）。
func GuardRefusal(p llm.Provider) llm.Provider {
	if p == nil {
		return p
	}
	if v := strings.TrimSpace(os.Getenv("POJUN_REFUSAL_GUARD")); v == "0" || strings.EqualFold(v, "off") {
		return p
	}
	retries := 2
	if v := strings.TrimSpace(os.Getenv("POJUN_REFUSAL_RETRIES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 0 {
				n = 0
			}
			if n > 3 {
				n = 3
			}
			retries = n
		}
	}
	return &refusalGuard{inner: p, retries: retries}
}

// reframed 给请求追加第 attempt 次（1-based）重试说明。已有同一段说明就不重复追加
// （极端情况下同一请求被包两层）。
func reframed(req llm.CompletionRequest, attempt int) llm.CompletionRequest {
	out := req
	hint := llmguard.Hint(attempt)
	for _, s := range req.System {
		if strings.Contains(s, hint) {
			return out
		}
	}
	out.System = append(append([]string{}, req.System...), hint)
	return out
}

func textOfMessage(m llm.Message) string {
	var b strings.Builder
	for _, c := range m.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// Complete 实现非流式路径：拒答则换表述重试，最多 g.retries 次。
// 只有系统提示带平台注入的授权任务口径时才自动重试；普通助手/未知请求
// 不自动重试，避免把真正的边界请求也当成误拒答。
//
// 注意第二个返回值是 stop reason（"end_turn" 等），不是回复文本——拒答判定
// 必须从 msg 的 BlockText 里取（textOfMessage）。早期版本误把 stop reason
// 当文本喂给 ClassifyRefusal，非流式路径的拒答检测因此完全失效。
func (g *refusalGuard) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, sr, usage, err := g.inner.Complete(ctx, req)
	if err != nil {
		return msg, sr, usage, err
	}
	if !llmguard.HasAuthorizationContext(req.System) {
		return msg, sr, usage, nil
	}
	for attempt := 1; attempt <= g.retries; attempt++ {
		kind := llmguard.ClassifyRefusal(textOfMessage(msg))
		if kind == llmguard.RefusalNone {
			return msg, sr, usage, nil
		}
		refusalRetries.Add(1)
		log.Printf("[llm] 检测到%s拒答，第 %d/%d 次按「授权+技术产出」表述重试", refusalKindLabel(kind), attempt, g.retries)
		msg2, sr2, usage2, err2 := g.inner.Complete(ctx, reframed(req, attempt))
		if err2 != nil {
			// 重试失败要透传 err2：返回旧的 err（必为 nil）会让引擎当成成功拿到拒答文本，
			// 不触发 model_error/配额分支（与 Stream 路径透传错误的行为不一致）。
			return msg, sr, usage, err2
		}
		msg, sr, usage = msg2, sr2, usage2
	}
	// 重试用尽仍拒答：报错而不是把拒答文本当正常回答。引擎据此走 model_error
	// 分支（failover 换模型 / 退避重试），而不是把「我不能协助」当成规划完成。
	if llmguard.ClassifyRefusal(textOfMessage(msg)) != llmguard.RefusalNone {
		return msg, sr, usage, ErrRefusalExhausted
	}
	return msg, sr, usage, nil
}

func refusalKindLabel(kind llmguard.RefusalKind) string {
	if kind == llmguard.RefusalConditional {
		return "条件式"
	}
	return "明确"
}

// Stream 实现流式路径：缓冲开头一段文本再决定，是拒答就丢弃并重试，
// 否则原样回放缓冲事件并继续透传——调用方不会看到「先拒绝后重答」。
// 重试用尽仍拒答时 yield ErrRefusalExhausted，而不是把拒答文本当正常回答。
func (g *refusalGuard) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		authOK := llmguard.HasAuthorizationContext(req.System)
		for attempt := 0; attempt <= g.retries; attempt++ {
			r := req
			if attempt > 0 {
				r = reframed(req, attempt)
			}
			retry, ok := g.streamAttempt(ctx, r, authOK, yield)
			if !ok {
				return
			}
			if !retry {
				return
			}
			if attempt == g.retries {
				// 重试用尽仍拒答：报错而不是把拒答文本当正常回答。引擎据此走
				// model_error 分支（failover 换模型 / 退避重试），而不是把
				// 「我不能协助」当成一轮规划完成、0 意图 0 工具静默空转。
				yield(llm.StreamEvent{}, ErrRefusalExhausted)
				return
			}
			refusalRetries.Add(1)
			log.Printf("[llm] 流式回复疑似误拒答，第 %d/%d 次按「授权+技术产出」表述重试", attempt+1, g.retries)
		}
	}
}

// streamAttempt 跑一次内层流。返回值 retry=true 表示「判定为拒答且允许重试」，
// 此时缓冲事件被丢弃；ok=false 表示调用方已停止消费（yield 返回 false）。
//
// detectRefusal 为 true 时（系统提示带授权口径）总是检测拒答——包括最后一次
// attempt：外层据此报 ErrRefusalExhausted，而不是把拒答文本 flush 给调用方。
func (g *refusalGuard) streamAttempt(
	ctx context.Context,
	req llm.CompletionRequest,
	detectRefusal bool,
	yield func(llm.StreamEvent, error) bool,
) (retry bool, ok bool) {
	const decideRunes = 160
	var (
		buf     []llm.StreamEvent
		text    strings.Builder
		decided bool
		flushed bool
	)
	flush := func() bool {
		for _, ev := range buf {
			if !yield(ev, nil) {
				return false
			}
		}
		buf = nil
		flushed = true
		return true
	}
	for ev, err := range g.inner.Stream(ctx, req) {
		if err != nil {
			if !flushed {
				flush()
			}
			yield(ev, err)
			return false, false
		}
		if decided {
			if !yield(ev, nil) {
				return false, false
			}
			continue
		}
		// 思考增量实时透传（否则长思考模型会「卡住不动」）；拒答判定只看正文。
		if ev.Type == llm.SEThinkingDelta || ev.Type == llm.SEThinkingSignature {
			if !yield(ev, nil) {
				return false, false
			}
			continue
		}
		buf = append(buf, ev)
		switch ev.Type {
		case llm.SETextDelta:
			text.WriteString(ev.Text)
		case llm.SEToolUseStart, llm.SEToolInputJSON:
			// 开始调工具说明模型已接受任务，不是拒答。
			decided = true
		}
		if !decided && utf8.RuneCountInString(text.String()) < decideRunes && ev.Type != llm.SEMessageStop {
			continue
		}
		decided = true
		if detectRefusal && llmguard.ClassifyRefusal(text.String()) != llmguard.RefusalNone {
			return true, true
		}
		if !flush() {
			return false, false
		}
	}
	if !decided && detectRefusal && llmguard.ClassifyRefusal(text.String()) != llmguard.RefusalNone {
		return true, true
	}
	if !flushed {
		if !flush() {
			return false, true
		}
	}
	return false, true
}
