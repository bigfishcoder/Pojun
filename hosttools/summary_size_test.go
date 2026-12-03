package hosttools

import (
	"encoding/json"
	"strings"
	"testing"
)

// graph_overview 里带用途的工具清单不能把上下文撑爆——它每轮都进 prompt。
//
// 预算上调到 8000（2026-12 武器库补齐后 92 项已用 ~5.6KB）。取舍理由：
// available 是「模型能用什么」的唯一来源，砍项或砍用途的代价（选错工具/不敢用）
// 远高于每轮多几 KB；真到撑不住的规模，该改成按攻击面分组注入而不是全量平铺。
//
// 注：同一份家底在 worker 侧走 SummaryText（已改成按攻击面分组，含分组小标题），
// 体积上限见 agent 包的 TestWorkerToolListStaysCompact（9000），两者口径一致。
func TestSummaryStaysCompact(t *testing.T) {
	s := Summary()
	b, _ := json.Marshal(s)
	if len(b) > 8000 {
		t.Errorf("工具清单 %d 字节，太大会撑爆每轮 prompt", len(b))
	}
	// 每项都必须带用途（模型要知道这个工具是干嘛的）
	avail, _ := s["available"].([]string)
	withPurpose := 0
	for _, a := range avail {
		if strings.Contains(a, ": ") {
			withPurpose++
		}
	}
	if len(avail) > 0 && withPurpose < len(avail) {
		t.Errorf("只有 %d/%d 项带用途", withPurpose, len(avail))
	}
	t.Logf("available=%d missing=%d bytes=%d", len(avail), len(s["missing"].([]string)), len(b))
}
