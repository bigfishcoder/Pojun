package db

import (
	"regexp"
	"testing"
)

// v8 规则：http_request 的写方法必须交模型研判；读方法与非 HTTP 工具的
// JSON 不得误命中。规则匹配的是 tool_input 原文（JSON），所以正例/反例
// 都按序列化后的形状来写。
func TestHTTPWriteMethodRule(t *testing.T) {
	byName := builtinRulesByName()
	rule, ok := byName["[内置] 写方法 HTTP 请求"]
	if !ok {
		t.Fatal("缺少内置规则「写方法 HTTP 请求」")
	}
	if rule.seedBatch != "v8" {
		t.Fatalf("规则批次 = %s，期望 v8", rule.seedBatch)
	}
	if rule.class != classJudge || rule.action != "judge" {
		t.Fatalf("规则应为 judge，实际 class=%s action=%s", rule.class, rule.action)
	}
	if rule.timeoutAction != judgeTimeoutActionAllow {
		t.Fatalf("超时动作应为 allow（模型抖动不该卡死无人值守任务），实际 %s", rule.timeoutAction)
	}

	re := regexp.MustCompile(rule.pattern)
	pos := []string{
		`{"url":"https://t/api/order","method":"POST","body_json":"{\"amount\":0.01}"}`,
		`{"url":"https://t/api/withdraw","method":"post"}`,
		`{"method": "PUT", "url":"https://t/api/user/payout"}`,
		`{"method":"PATCH","url":"https://t/api/order/1"}`,
		`{"method":"DELETE","url":"https://t/api/order/1"}`,
	}
	for _, in := range pos {
		if !re.MatchString(in) {
			t.Errorf("写方法漏命中：%s", in)
		}
	}

	neg := []string{
		`{"url":"https://t/api/user","method":"GET"}`,
		`{"url":"https://t/api/user"}`, // method 省略 = GET
		`{"url":"https://t/api/user","method":"HEAD"}`,
		`{"url":"https://t/api/user","method":"OPTIONS"}`,
	}
	for _, in := range neg {
		if re.MatchString(in) {
			t.Errorf("只读方法被误命中：%s", in)
		}
	}
}

// 同一语义的第二种形态：写请求走脚本而不是 http_request。只认显式写方法，
// 裸 -d/--data（查询接口探测也常用）不能误伤。
func TestScriptWriteMethodRule(t *testing.T) {
	byName := builtinRulesByName()
	rule, ok := byName["[内置] 脚本内写方法请求"]
	if !ok {
		t.Fatal("缺少内置规则「脚本内写方法请求」")
	}
	if rule.seedBatch != "v8" || rule.class != classJudge {
		t.Fatalf("规则批次/类别不对：%s/%s", rule.seedBatch, rule.class)
	}
	re := regexp.MustCompile(rule.pattern)
	pos := []string{
		`curl -sk -X POST https://t/api/red-packets/claim -d '{}'`,
		`python3 -c "import requests; requests.post('https://t/api/order', json={'amount':0})"`,
		`wget --post-data='a=1' https://t/api/claim`,
		`fetch('/api/withdraw', {method: "PUT", body: b})`,
		`req = http.NewRequest("POST", url, body)`,
		`requests.delete('https://t/api/user/1')`,
	}
	for _, in := range pos {
		if !re.MatchString(in) {
			t.Errorf("脚本写方法漏命中：%s", in)
		}
	}
	neg := []string{
		`curl -s 'https://t/api/orders?page=1'`,
		`curl -s -d 'q=test' https://t/api/search`, // 裸 -d：查询接口常用，不能判成写方法
		`requests.get('https://t/api/user/1')`,
		`python3 -m http.server 8080`,
		`grep -r "POST" ./src`,
	}
	for _, in := range neg {
		if re.MatchString(in) {
			t.Errorf("脚本写方法误伤：%s", in)
		}
	}
}
