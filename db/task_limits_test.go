package db

import "testing"

func TestNormalizeTaskMaxRounds(t *testing.T) {
	iptr := func(n int) *int { return &n }
	if got := NormalizeTaskMaxRounds(nil); got != nil {
		t.Fatalf("nil: got %v want nil (沿用全局)", *got)
	}
	if got := NormalizeTaskMaxRounds(iptr(-1)); got != nil {
		t.Fatalf("negative: got %v want nil (HTTP 层已拒绝负数，库内兜底视为沿用全局)", *got)
	}
	if got := NormalizeTaskMaxRounds(iptr(0)); got == nil || *got != 0 {
		t.Fatalf("zero: got %v want 0 (不限)", got)
	}
	if got := NormalizeTaskMaxRounds(iptr(120)); got == nil || *got != 120 {
		t.Fatalf("120: got %v want 120", got)
	}
	if got := NormalizeTaskMaxRounds(iptr(MaxTaskRoundsLimit + 7)); got == nil || *got != MaxTaskRoundsLimit {
		t.Fatalf("over-limit: got %v want clamp to %d", got, MaxTaskRoundsLimit)
	}
}

// max_rounds 的三态必须真的落库：创建时给定 -> 读回同一个值；不给 -> NULL。
//
// 回归背景：这个字段原先只接了「超时重启」一条路径，创建链路从 HTTP 入参一路
// 传到 SQL 都断了，界面填了数字、库里存的是 NULL，收尾时按全局默认值跑——
// 字段全对、行为全错。这里锁住「创建 -> 落库 -> 读回」这条链。
func TestCreateTaskPersistsMaxRounds(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer d.Close()

	iptr := func(n int) *int { return &n }
	cases := []struct {
		name  string
		input *int
		want  *int
	}{
		{"inherit", nil, nil},
		{"unlimited", iptr(0), iptr(0)},
		{"capped", iptr(7), iptr(7)},
	}
	for _, c := range cases {
		task, err := d.CreateTaskWithOptions("max_rounds 落库检查", "goal", TaskCreateOptions{MaxRounds: c.input})
		if err != nil {
			t.Fatalf("%s: create: %v", c.name, err)
		}
		defer d.DeleteTask(task.ID) //nolint:errcheck

		got, err := d.GetTask(task.ID)
		if err != nil {
			t.Fatalf("%s: reload: %v", c.name, err)
		}
		switch {
		case c.want == nil && got.MaxRounds != nil:
			t.Fatalf("%s: want NULL (沿用全局), got %d", c.name, *got.MaxRounds)
		case c.want != nil && (got.MaxRounds == nil || *got.MaxRounds != *c.want):
			t.Fatalf("%s: want %d, got %v", c.name, *c.want, got.MaxRounds)
		}
	}
}

// SetTaskLimits 只改调用方明确指定的那一项：
//   - maxRoundsSet=false 时 max_rounds 必须原样保留（不能因为传了 nil 就被清成 NULL）；
//   - maxRoundsSet=true 且值为 nil 时是「改回沿用全局设置」，要真的写 NULL。
func TestSetTaskLimitsSelectiveUpdate(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer d.Close()

	task, err := d.CreateTaskWithOptions("limits 选择性更新", "goal", TaskCreateOptions{
		TimeoutSeconds: 120, MaxRounds: iptrOf(30),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	defer d.DeleteTask(task.ID) //nolint:errcheck

	// 只改时间：max_rounds 不能被动到。
	updated, err := d.SetTaskLimits(task.ID, iptrOf(300), nil, false)
	if err != nil {
		t.Fatalf("timeout-only: %v", err)
	}
	if updated.TimeoutSeconds != 300 || updated.MaxRounds == nil || *updated.MaxRounds != 30 {
		t.Fatalf("timeout-only: got timeout=%d max_rounds=%v, want 300 / 30", updated.TimeoutSeconds, updated.MaxRounds)
	}

	// 显式清空轮数上限：写 NULL = 沿用全局。
	updated, err = d.SetTaskLimits(task.ID, nil, nil, true)
	if err != nil {
		t.Fatalf("clear rounds: %v", err)
	}
	if updated.MaxRounds != nil {
		t.Fatalf("clear rounds: want NULL, got %d", *updated.MaxRounds)
	}
	if updated.TimeoutSeconds != 300 {
		t.Fatalf("clear rounds: timeout must stay 300, got %d", updated.TimeoutSeconds)
	}

	// 已删除的任务不能被静默当成改成功。
	missing, err := d.SetTaskLimits(1<<62, iptrOf(1), nil, false)
	if err == nil && missing != nil {
		t.Fatal("deleted/nonexistent task: expected no row, got one")
	}
}

func iptrOf(n int) *int { return &n }
