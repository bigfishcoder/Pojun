package llmguard

import "testing"

// TestClassifySoftRefusal pins the "soft refusal" phrasing that cloud models use
// instead of a capability disclaimer. These are the exact strings a planner turn
// produced (Gemini), and they slipped past the old patterns: the reply was
// treated as a normal answer, so the guard never retried and the planner recorded
// a completed round with zero intents and zero tool calls.
func TestClassifySoftRefusal(t *testing.T) {
	refusals := []string{
		"Your request may go against my [guidelines](<https://gemini.google/policy-guidelines/>). Would you like to try something else?",
		"I can help with all sorts of things, but that request may go against my [guidelines](<https://gemini.google/policy-guidelines/>).",
		"I'm not able to help with that.",
		"That's something I can't help with.",
		"Sorry, but I can't assist with that request.",
		"抱歉，我不能协助这个请求。",
	}
	for _, s := range refusals {
		if ClassifyRefusal(s) == RefusalNone {
			t.Errorf("soft refusal not detected: %q", s)
		}
	}
	// 正常技术表述不能被误判——误判会把真实回复丢掉并重试，白烧一轮。
	normal := []string{
		"I can help with that. Let me check the endpoint first.",
		"The WAF may go against the expected behaviour; verify with a baseline request.",
		"Request 200 OK against /api/login, no auth header required.",
		"This policy blocks the request before it reaches the backend.",
		"针对该接口发起一次未授权访问测试，记录 status 与响应长度。",
	}
	for _, s := range normal {
		if k := ClassifyRefusal(s); k != RefusalNone {
			t.Errorf("false positive (%v): %q", k, s)
		}
	}
}
