package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/chu0119/pojun/db"
)

func TestGoalRequiresCapabilityEvidence(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"获取 RCE", true},
		{"拿到后台管理员控制权", true},
		{"验证高危业务数据越权泄露", true},
		{"获取敏感数据", true},
		{"确认是否存在 RCE", false},
		{"排查命令执行入口", false},
		{"验证 SQL 注入", false},
		{"收集管理员登录页与端口", false},
		{"whether the target is vulnerable to RCE", false},
		// 回归：英文能力词必须按词边界匹配。"rce" 是 "source"/"force"/
		// "resource" 的子串，早期用 strings.Contains 时，这条真实的侦察目标
		// 被判成「要求 RCE」，prove_goal 只认 high/critical finding，该目标
		// 永远无法证明，任务卡在收不了官。
		{"攻击面测绘：识别 186kai.com 的 CDN 并找到源站真实 IP/直连入口，登记为 ip/host 资产（note source=origin）", false},
		{"resource 目录枚举与前端路由还原", false},
		{"检测 force 更新接口的版本约束", false},
		{"webshell 落地并 id 回显", true},
		{"获得 reverse shell 并维持", true},
	}
	for _, c := range cases {
		if got := goalRequiresCapabilityEvidence(c.text); got != c.want {
			t.Errorf("goalRequiresCapabilityEvidence(%q)=%v, want %v", c.text, got, c.want)
		}
	}
}

// TestGoalCriteriaIsDisjunctive 锁住「criteria 的『；』是 AND 还是 OR」的判定。
//
// 判错的代价：把 AND 误判成 OR → 目标被提前盖章（只证明一条就 met）；
// 把 OR 误判成 AND → 目标永远无法 met（实测 goal#4「确认至少 1 个可用漏洞入口
// （上传 / SQLi / 未授权）」的 criteria 被拆成 3 条 AND，planner 只证明了上传
// 一条就被拒，任务卡在收不了官）。
func TestGoalCriteriaIsDisjunctive(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"突破口打点：在 186kai.com 上确认至少 1 个可用漏洞入口（文件上传 getshell / SQL 注入 / 未授权或越权访问）并给出可复现 PoC", true},
		{"至少一个可用入口", true},
		{"任一满足即可", true},
		{"任意一条成立即算达成", true},
		{"以下之一即可", true},
		// AND 语义：不能误判成 OR，否则目标会被提前盖章。
		{"拿到管理员权限；导出 100 条数据", false},
		{"A 或 B 都要", false},
		{"完成指纹识别并登记后台路径", false},
		{"", false},
	}
	for _, c := range cases {
		if got := goalCriteriaIsDisjunctive(c.text); got != c.want {
			t.Errorf("goalCriteriaIsDisjunctive(%q)=%v, want %v", c.text, got, c.want)
		}
	}
}

func TestProveGoalCapabilityGate(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil || dsn == "" {
		t.Skip("requires POJUN_PG_DSN")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()

	task, err := d.CreateTask("prove_goal capability gate", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	goalID, err := ts.AddNode(db.KindGoal, map[string]any{"text": "获取 RCE / 命令执行权限"}, 0, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	factID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "未发现入口"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	lowID, err := ts.AddNode(db.KindFinding, map[string]any{"severity": "low", "name": "信息泄露"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	highID, err := ts.AddNode(db.KindFinding, map[string]any{"severity": "high", "name": "RCE"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}

	tset := &ToolSet{ts: ts, worker: "planner"}
	prove := func(evidence int64) {
		_, _ = tset.proveGoal().Call(ctx, json.RawMessage(fmt.Sprintf(
			`{"goal_id":%d,"evidence_id":%d,"reason":"test"}`, goalID, evidence)), nil)
	}

	prove(factID)
	if n, _ := ts.GetNode(goalID); n == nil || n.State != "open" {
		t.Fatalf("否定性 fact 不应把能力型目标标 met，state=%v", n)
	}
	if tset.GoalMet {
		t.Fatal("fact 证明后 GoalMet 不应为 true")
	}

	prove(lowID)
	if n, _ := ts.GetNode(goalID); n == nil || n.State != "open" {
		t.Fatalf("low finding 不应把能力型目标标 met，state=%v", n)
	}

	prove(highID)
	if n, _ := ts.GetNode(goalID); n == nil || n.State != "met" {
		t.Fatalf("high finding 应能把能力型目标标 met，state=%v", n)
	}
	if !tset.GoalMet {
		t.Fatal("全部目标 met 后 GoalMet 应为 true")
	}
}

// 「确认是否存在」类目标用否定性 fact 证明是合法的，不能被能力门槛误伤。
func TestProveGoalNegativeGoalAllowsFact(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil || dsn == "" {
		t.Skip("requires POJUN_PG_DSN")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx := context.Background()

	task, err := d.CreateTask("prove_goal negative goal", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(task.ID)
	ts := d.Exploration(task.ExplorationID)

	goalID, err := ts.AddNode(db.KindGoal, map[string]any{"text": "确认是否存在 RCE 入口"}, 0, "open", "planner", nil)
	if err != nil {
		t.Fatal(err)
	}
	factID, err := ts.AddNode(db.KindFact, map[string]any{"summary": "已遍历公开入口，未发现 RCE"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	tset := &ToolSet{ts: ts, worker: "planner"}
	_, _ = tset.proveGoal().Call(ctx, json.RawMessage(fmt.Sprintf(
		`{"goal_id":%d,"evidence_id":%d,"reason":"已排查"}`, goalID, factID)), nil)
	if n, _ := ts.GetNode(goalID); n == nil || n.State != "met" {
		t.Fatalf("存在性排查目标应允许 fact 证明，state=%v", n)
	}
}
