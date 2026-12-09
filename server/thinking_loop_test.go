package server

import "testing"

// TestThinkingLoopDetectorFiresOnRepeatedTemplate 锁住「连续 3 条相同 thinking
// 判定为模板循环」的行为。实测 i19 的 thinking 里同一段英文模板出现 6 次，
// 中间夹着 "..." 和空 thinking——工具调用各不相同，repeatTracker 一次没触发。
func TestThinkingLoopDetectorFiresOnRepeatedTemplate(t *testing.T) {
	d := &thinkingLoopDetector{}
	tmpl := "Let me look at the current state of the code and plan the next step. I need to review the test structure, make the small fix, then run the program to confirm everything still passes."
	if d.observe(tmpl) {
		t.Fatal("第 1 条不应触发")
	}
	if d.observe(tmpl) {
		t.Fatal("第 2 条不应触发")
	}
	if !d.observe(tmpl) {
		t.Fatal("连续第 3 条相同 thinking 应触发纠偏")
	}
}

// TestThinkingLoopDetectorIgnoresDistinctThinking 真实推演每轮内容不同，不能误伤。
func TestThinkingLoopDetectorIgnoresDistinctThinking(t *testing.T) {
	d := &thinkingLoopDetector{}
	for _, s := range []string{
		"目标：验证 /api/movies/{id} 是否存在 SQL 注入。构件：单引号/布尔/时间盲注三组 payload。顺序：先打单引号看报错。第一条命令：curl -s 'https://api.kyyl.top/api/movies/1%27'",
		"上一步返回 500 且响应体含 SQL 语法错误，说明参数进了 SQL。下一步用布尔盲注确认：AND 1=1 vs AND 1=2 的响应长度差。",
		"布尔盲注无差异，可能被 WAF 拦。换时间盲注：sleep(3) 看响应耗时。",
		"时间盲注也无差异，这个参数大概率是参数化的。写回否定结论，收场。",
	} {
		if d.observe(s) {
			t.Fatalf("不同内容的 thinking 不应触发: %q", s)
		}
	}
}

// TestThinkingLoopDetectorNudgeCap 纠偏次数有上限，防止模型反复权衡同一件事时
// 被无限打断（活锁）。
func TestThinkingLoopDetectorNudgeCap(t *testing.T) {
	d := &thinkingLoopDetector{}
	tmpl := "Let me look at the current state of the code and plan the next step."
	fired := 0
	for i := 0; i < 30; i++ {
		if d.observe(tmpl) {
			fired++
		}
	}
	if fired != thinkingLoopMaxNudges {
		t.Fatalf("纠偏次数=%d，应为 %d", fired, thinkingLoopMaxNudges)
	}
}

// TestThinkingFingerprintNormalizesWhitespace 指纹必须折叠空白：流式增量拼出的
// thinking 换行/缩进不稳定，不折叠会把同一段模板判成不同内容。
func TestThinkingFingerprintNormalizesWhitespace(t *testing.T) {
	a := thinkingFingerprint("Let me look at\nthe current state   of the code")
	b := thinkingFingerprint("Let me look at the current state of the code")
	if a != b {
		t.Fatalf("空白折叠后应相同: %q vs %q", a, b)
	}
}
