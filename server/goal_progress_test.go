package server

import "testing"

// TestGoalChallengedDetectsMarker 锁住目标反证标记的解析：只有 payload 里真的
// 有 challenge 对象才算反证，空 payload / 非法 JSON / 其他字段都不算。
func TestGoalChallengedDetectsMarker(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
		want    bool
	}{
		{"empty", nil, false},
		{"blank-object", []byte(`{}`), false},
		{"plain-goal", []byte(`{"text":"get admin"}`), false},
		{"invalid-json", []byte(`{not json`), false},
		{"challenged", []byte(`{"text":"x","challenge":{"reason":"判据与证据冲突"}}`), true},
		{"null-challenge", []byte(`{"challenge":null}`), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := goalChallenged(tc.payload); got != tc.want {
				t.Fatalf("goalChallenged(%s) = %v, want %v", tc.payload, got, tc.want)
			}
		})
	}
}

// TestTaskGoalProgressExcludesChallenged 锁住收尾达成率的计数口径：已被
// challenge_goal 反证的目标既不算达成，也不进未达成分母。任务是 2 met + 1
// challenged + 1 open 时，分母必须只剩 2（1 met + 1 open），而不是 4。
func TestTaskGoalProgressExcludesChallenged(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()

	task, err := m.CreateTask("goal progress challenged", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if task.Store == nil {
		t.Fatal("task.Store 为 nil")
	}

	metID, err := task.Store.AddGoal(map[string]any{"text": "已达成"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(metID, "met"); err != nil {
		t.Fatal(err)
	}
	challengedID, err := task.Store.AddGoal(map[string]any{"text": "存疑待裁决"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.MergeGoalPayload(challengedID, map[string]any{
		"challenge": map[string]any{"reason": "目标判据与证据冲突"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := task.Store.AddGoal(map[string]any{"text": "仍未达成"}, "human"); err != nil {
		t.Fatal(err)
	}

	met, total, challenged, abandoned := taskGoalProgress(task)
	if met != 1 || total != 2 || challenged != 1 || abandoned != 0 {
		t.Fatalf("taskGoalProgress = (%d, %d, %d, %d), want (1, 2, 1, 0)", met, total, challenged, abandoned)
	}

	// 反证目标不进分母后，收尾终态由剩余目标决定：仍有 1 个未达成 → timeout。
	if status := settleTerminalStatus(met, total, "auto_idle", false); status != "timeout" {
		t.Fatalf("settleTerminalStatus = %q, want timeout", status)
	}
}

// TestTaskGoalProgressAllChallengedConverges 是上一条的边界：剩余目标全部被反证
// 时，分母归零 → settle 走无目标语义，auto_idle 收尾落 done，而不是 0/N 的 timeout。
func TestTaskGoalProgressAllChallengedConverges(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()

	task, err := m.CreateTask("goal progress all challenged", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	metID, err := task.Store.AddGoal(map[string]any{"text": "已达成"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(metID, "met"); err != nil {
		t.Fatal(err)
	}
	challengedID, err := task.Store.AddGoal(map[string]any{"text": "存疑待裁决"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.MergeGoalPayload(challengedID, map[string]any{
		"challenge": map[string]any{"reason": "不可达成"},
	}); err != nil {
		t.Fatal(err)
	}

	met, total, challenged, abandoned := taskGoalProgress(task)
	if met != 1 || total != 1 || challenged != 1 || abandoned != 0 {
		t.Fatalf("taskGoalProgress = (%d, %d, %d, %d), want (1, 1, 1, 0)", met, total, challenged, abandoned)
	}
	if status := settleTerminalStatus(met, total, "auto_idle", false); status != "done" {
		t.Fatalf("settleTerminalStatus = %q, want done", status)
	}
}

// TestTaskGoalProgressExcludesAbandoned 锁住自主裁决口径：abandon_goal 标记为
// abandoned 的目标不进未达成分母——planner 自己判的技术不可达，不该让任务落 timeout。
func TestTaskGoalProgressExcludesAbandoned(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()

	task, err := m.CreateTask("goal progress abandoned", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	metID, err := task.Store.AddGoal(map[string]any{"text": "已达成"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(metID, "met"); err != nil {
		t.Fatal(err)
	}
	abandonedID, err := task.Store.AddGoal(map[string]any{"text": "技术不可达"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Store.MergeGoalPayload(abandonedID, map[string]any{
		"abandon": map[string]any{"reason": "路径穷尽"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := task.Store.SetNodeState(abandonedID, "abandoned"); err != nil {
		t.Fatal(err)
	}

	met, total, challenged, abandoned := taskGoalProgress(task)
	if met != 1 || total != 1 || challenged != 0 || abandoned != 1 {
		t.Fatalf("taskGoalProgress = (%d, %d, %d, %d), want (1, 1, 0, 1)", met, total, challenged, abandoned)
	}
	if status := settleTerminalStatus(met, total, "auto_idle", false); status != "done" {
		t.Fatalf("settleTerminalStatus = %q, want done", status)
	}
}
