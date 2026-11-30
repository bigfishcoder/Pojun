package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// 本地靶场实测：POST /api/tasks 没有描述长度上限，1 MiB 的描述直接 201 入库；
// 描述会进 planner/worker 的提示前缀、也会被任务列表原样返回，等于每轮烧 token。
func TestValidateTaskText(t *testing.T) {
	if err := validateTaskText("description", strings.Repeat("a", maxTaskTextLen)); err != nil {
		t.Fatalf("恰好上限应通过: %v", err)
	}
	if err := validateTaskText("description", strings.Repeat("a", maxTaskTextLen+1)); err == nil {
		t.Fatal("超限 1 字节应拒绝")
	}
	if err := validateTaskText("goal", strings.Repeat("攻", maxTaskTextLen/3)); err != nil {
		t.Fatalf("中文在上限内应通过: %v", err)
	}
}

func TestCreateTaskRejectsOversizedDescription(t *testing.T) {
	body := `{"description":"` + strings.Repeat("a", maxTaskTextLen+1) + `","goal":"g"}`
	rec := httptest.NewRecorder()
	// 校验发生在任何 DB/Manager 访问之前，空 Server 足够。
	(&Server{}).createTask(rec, httptest.NewRequest("POST", "/api/tasks", strings.NewReader(body)))
	if rec.Code != 400 {
		t.Fatalf("超长描述应 400，得到 %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "description 过长") {
		t.Fatalf("错误文案应指出字段，得到 %s", rec.Body.String())
	}
}
