package db

import "time"

// ReopenTransientBlockedIntents 重开「因瞬时基础设施故障被 blocked」的意图。
//
// 背景：LLM 端点 DNS 解析失败（lookup xxx: no such host）或连接被拒时，worker
// 的整轮 run 会以 error 收场，意图落 blocked。但这不是「这个方向打不动」，而是
// 「此刻连不上模型」——网络恢复后本该继续。实测 3 条意图因 DNS 故障从上午卡到
// 下午，任务看着完成实则漏测。
//
// 只处理：
//   - 运行中、未暂停、未删除的任务（终态任务重开只会变成没人执行的死状态）；
//   - blocked_reason 以 net_transient: 开头的意图（engine 打的标记）；
//   - 已过 minAge 退避窗口的（DNS 还没恢复就立刻重跑会形成快速失败循环）；
//   - payload.net_retry 未达 maxRetry 的（超过上限视为端点长期不可用，放弃）。
//
// 返回重开的条数。
func (d *DB) ReopenTransientBlockedIntents(maxRetry int, minAge time.Duration) (int64, error) {
	res, err := d.Exec(`UPDATE exploration_nodes n
SET state='open', completed_at=NULL, blocked_reason=NULL
FROM tasks t
WHERE n.exploration_id = t.exploration_id
  AND t.deleted_at IS NULL AND t.status='running' AND NOT t.paused
  AND n.kind='intent' AND n.state='blocked'
  AND n.blocked_reason LIKE 'net_transient:%'
  AND n.completed_at IS NOT NULL
  AND n.completed_at < now() - make_interval(secs => $1)
  AND COALESCE((n.payload->>'net_retry')::int,0) < $2`,
		int(minAge.Seconds()), maxRetry)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}
