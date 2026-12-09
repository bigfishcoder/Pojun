package db

import "testing"

// TestHasOpenGoalIgnoresChallenged 锁住 goalless 判定：已被 challenge_goal 反证
// 的目标（payload 带 challenge）不再算「还有目标要推进」。否则「剩余目标全部
// 存疑待裁决」的任务永远进不了 goalless 收尾分支，只能烧到 auto_idle 再被误判
// timeout（任务 2，2026-12-09）。
func TestHasOpenGoalIgnoresChallenged(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	expID, err := d.CreateExploration("goal-challenge", "目标反证收尾")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	es := d.Exploration(expID)

	g1, err := es.AddGoal(map[string]any{"text": "open goal"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if open, err := es.HasOpenGoal(); err != nil || !open {
		t.Fatalf("HasOpenGoal = (%v, %v), want (true, nil) for one open goal", open, err)
	}

	// met 目标不再算 open。
	if err := es.SetNodeState(g1, "met"); err != nil {
		t.Fatal(err)
	}
	if open, err := es.HasOpenGoal(); err != nil || open {
		t.Fatalf("HasOpenGoal = (%v, %v), want (false, nil) after met", open, err)
	}

	// 反证目标也不算 open：planner 不再为它派意图。
	g2, err := es.AddGoal(map[string]any{"text": "challenged goal"}, "human")
	if err != nil {
		t.Fatal(err)
	}
	if err := es.MergeGoalPayload(g2, map[string]any{
		"challenge": map[string]any{"reason": "判据不可达成"},
	}); err != nil {
		t.Fatal(err)
	}
	if open, err := es.HasOpenGoal(); err != nil || open {
		t.Fatalf("HasOpenGoal = (%v, %v), want (false, nil) for challenged-only goal", open, err)
	}

	// 新增一个未被反证的 open 目标 → 重新算有目标要推进。
	if _, err := es.AddGoal(map[string]any{"text": "fresh goal"}, "human"); err != nil {
		t.Fatal(err)
	}
	if open, err := es.HasOpenGoal(); err != nil || !open {
		t.Fatalf("HasOpenGoal = (%v, %v), want (true, nil) with a fresh open goal", open, err)
	}
}
