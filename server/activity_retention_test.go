package server

import (
	"context"
	"testing"
	"time"
)

// activity 留存：旧轨迹可删，但每个 node 的最后一条 result/text 必须保留
// （get_worker_output 依赖它取 worker 结论）。
func TestActivityRetentionProtectsLastResult(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	var expID int64
	if err := m.pg.QueryRowContext(ctx, `INSERT INTO explorations(goal) VALUES('activity-retention-test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })

	mkNode := func() int64 {
		var id int64
		if err := m.pg.QueryRowContext(ctx, `INSERT INTO exploration_nodes(exploration_id, kind, state, payload) VALUES($1,'fact','confirmed','{}') RETURNING id`, expID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	n1, n2, n3 := mkNode(), mkNode(), mkNode()
	old := time.Now().Add(-48 * time.Hour)
	insert := func(nodeID int64, kind, summary string, at time.Time) {
		if _, err := m.pg.ExecContext(ctx, `INSERT INTO activity(exploration_id, node_id, worker, kind, summary, created_at) VALUES($1,$2,'test',$3,$4,$5)`, expID, nodeID, kind, summary, at); err != nil {
			t.Fatal(err)
		}
	}
	// n1: 旧 tool + 旧 result（最后一条，受保护）
	insert(n1, "tool", "old tool", old)
	insert(n1, "result", "final result", old.Add(time.Minute))
	// n2: 旧 text（最后一条，受保护）
	insert(n2, "text", "final text", old)
	// n3: 新记录（不在 cutoff 前，不参与统计）
	insert(n3, "tool", "fresh", time.Now())

	cutoff := time.Now().Add(-24 * time.Hour)
	st, err := m.pg.ActivityRetentionPreview(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if st.Candidates != 3 || st.Protected != 2 || st.Deletable != 1 {
		t.Fatalf("preview=%+v, want candidates=3 protected=2 deletable=1", st)
	}
	deleted, err := m.pg.PruneActivityBefore(ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted=%d, want 1", deleted)
	}
	// 再 preview：只剩受保护的两条旧记录，全部不可删。
	st, err = m.pg.ActivityRetentionPreview(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if st.Candidates != 2 || st.Deletable != 0 {
		t.Fatalf("after prune preview=%+v, want candidates=2 deletable=0", st)
	}
	// 受保护的 result/text 仍在。
	var kept int
	if err := m.pg.QueryRowContext(ctx, `SELECT count(*) FROM activity WHERE exploration_id=$1 AND node_id=$2 AND kind='result'`, expID, n1).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("n1 result kept=%d, want 1", kept)
	}
}
