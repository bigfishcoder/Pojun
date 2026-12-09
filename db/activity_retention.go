package db

// Activity 留存治理。
//
// activity 是执行轨迹（每次工具调用的输入/输出摘要），不是证据节点本身：
// finding/fact 的内容在 exploration_nodes 里，删 activity 不影响漏洞证据。
// 但长时间跑的任务 activity 会累积到几十万行，拖慢 get_worker_trace 与页面
// 分页。这里提供两个有界入口，由服务端留存巡检按设置调用：
//   - ActivityRetentionPreview：dry-run 统计可删条数；
//   - PruneActivityBefore：按批删除旧 activity。
//
// 保护规则：每个 node_id 的最后一条 result/text 记录永不删除——get_worker_output
// 靠它取 worker 结论；删了会让 planner 看到「尚无输出记录」。其余旧轨迹按时间清。

import (
	"context"
	"fmt"
	"time"
)

// ActivityRetentionStats 是一次 dry-run 的统计。
type ActivityRetentionStats struct {
	Candidates int64 `json:"candidates"` // 早于 cutoff 的总条数
	Protected  int64 `json:"protected"`  // 其中受保护（每个 node 的最后一条 result/text）
	Deletable  int64 `json:"deletable"`  // 可删条数
}

// protectedActivityIDsSQL 返回「cutoff 之前每个 node_id 最后一条 result/text」的
// id 集合。这是 get_worker_output 的数据来源，必须跨清理保留。限定 created_at < $1
// 让子查询只扫可删范围（cutoff 之后的记录本来就不删，无需保护），避免全表
// DISTINCT ON 排序拖慢大表。
const protectedActivityIDsSQL = `SELECT DISTINCT ON (node_id) id FROM activity
 WHERE node_id IS NOT NULL AND kind IN ('result','text') AND created_at < $1
 ORDER BY node_id, id DESC`

// ActivityRetentionPreview 统计 cutoff 之前的 activity 中有多少可删。
func (d *DB) ActivityRetentionPreview(ctx context.Context, cutoff time.Time) (ActivityRetentionStats, error) {
	var st ActivityRetentionStats
	if cutoff.IsZero() {
		return st, nil
	}
	if err := d.QueryRowContext(ctx, `
SELECT count(*),
       count(*) FILTER (WHERE id IN (`+protectedActivityIDsSQL+`))
FROM activity WHERE created_at < $1`, cutoff).Scan(&st.Candidates, &st.Protected); err != nil {
		return st, fmt.Errorf("统计 activity 留存: %w", err)
	}
	st.Deletable = st.Candidates - st.Protected
	return st, nil
}

// PruneActivityBefore 删除至多 batch 条 cutoff 之前的 activity（跳过受保护记录），
// 返回删除条数。调用方循环直到返回值 < batch。
func (d *DB) PruneActivityBefore(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = 1000
	}
	if cutoff.IsZero() {
		return 0, nil
	}
	res, err := d.ExecContext(ctx, `
DELETE FROM activity WHERE id IN (
  SELECT id FROM activity
  WHERE created_at < $1
    AND id NOT IN (`+protectedActivityIDsSQL+`)
  ORDER BY id LIMIT $2
)`, cutoff, batch)
	if err != nil {
		return 0, fmt.Errorf("删除过期 activity: %w", err)
	}
	return res.RowsAffected()
}
