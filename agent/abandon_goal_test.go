package agent

import (
	"strings"
	"testing"
)

// TestGoalAbandonedParsesMarker 锁住自主裁决标记的解析：payload 里带 abandon
// 对象才算已裁决，普通目标/空 payload 都不算。
func TestGoalAbandonedParsesMarker(t *testing.T) {
	raw := []byte(`{"text":"目标","abandon":{"reason":"路径穷尽","evidence_ids":[1,2]}}`)
	reason, ok := goalAbandoned(raw)
	if !ok || !strings.Contains(reason, "路径穷尽") {
		t.Fatalf("goalAbandoned 解析失败：ok=%v reason=%q", ok, reason)
	}
	if _, ok := goalAbandoned([]byte(`{"text":"正常目标"}`)); ok {
		t.Fatal("无 abandon 的目标不应被判为已裁决")
	}
	if _, ok := goalAbandoned(nil); ok {
		t.Fatal("空 payload 不应被判为已裁决")
	}
}
