package intercept

import "testing"

// http_request 必须进默认拦截工具集，否则内置规则「[内置] 写方法 HTTP 请求」
// 永远不会被评估——IsToolEnabled 不通过时 guard 直接放行，规则形同虚设。
// 这不是配置偏好，是让写方法规则生效的前置条件。
func TestHTTPRequestInDefaultEnabledTools(t *testing.T) {
	found := false
	for _, name := range defaultEnabledTools {
		if name == "http_request" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("http_request 不在 defaultEnabledTools：写方法 HTTP 规则将永远不会被评估")
	}
}
