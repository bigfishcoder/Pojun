package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// TestConsultModelRequiresInputs 锁住入参校验：review 要 plan，discuss 要 topic。
func TestConsultModelRequiresInputs(t *testing.T) {
	ts := &ToolSet{}
	tool := ts.consultModelTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"mode":"review"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "plan 必填") {
		t.Fatalf("review without plan: err=%v out=%q", err, res.Flatten())
	}
	res, err = tool.Call(context.Background(), json.RawMessage(`{"mode":"discuss"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "topic 必填") {
		t.Fatalf("discuss without topic: err=%v out=%q", err, res.Flatten())
	}
}

// TestConsultModelUnconfigured 锁住「没配咨询模型」时的可操作提示：不能静默成功。
func TestConsultModelUnconfigured(t *testing.T) {
	ts := &ToolSet{}
	tool := ts.consultModelTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"mode":"discuss","topic":"管理面还有哪些路径"}`), nil)
	if err != nil || !res.IsError || !strings.Contains(res.Flatten(), "未配置") {
		t.Fatalf("want unconfigured hint, err=%v out=%q", err, res.Flatten())
	}
}

// TestConsultModelDiscussWarnsOnMissingContext 锁住 discuss 无真实上下文时的警告：
// 结论必须被标注为推测，防止两个模型互相附和。
func TestConsultModelDiscussWarnsOnMissingContext(t *testing.T) {
	ts := &ToolSet{consultModel: func(_ context.Context, req ConsultRequest) (string, error) {
		return "试试 8081 端口的管理路径", nil
	}}
	tool := ts.consultModelTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"mode":"discuss","topic":"管理面还有哪些路径"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("err=%v out=%q", err, res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "只能当假设") {
		t.Fatalf("missing-context warning expected, got %q", res.Flatten())
	}
}

// TestConsultModelReviewPassesPlan 锁住 review 模式：计划透传给咨询函数，输出原样返回。
func TestConsultModelReviewPassesPlan(t *testing.T) {
	ts := &ToolSet{consultModel: func(_ context.Context, req ConsultRequest) (string, error) {
		return "我会怎么挡：" + req.Plan + "｜" + req.Mode, nil
	}}
	tool := ts.consultModelTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"mode":"review","plan":"打管理面","focus":"WAF"}`), nil)
	if err != nil || res.IsError {
		t.Fatalf("err=%v out=%q", err, res.Flatten())
	}
	got := res.Flatten()
	if !strings.Contains(got, "打管理面") || !strings.Contains(got, "review") {
		t.Fatalf("want review output, got %q", got)
	}
}
