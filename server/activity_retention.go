package server

// activity 留存策略（默认关闭）。
//
// activity 是执行轨迹，不是证据：删旧轨迹不影响 finding/fact 节点本身，但会
// 让 get_worker_trace 的历史步骤不可回看。因此默认 0=不清理，由操作员显式开启；
// DB 层的保护规则保证每个意图的最后一条 result/text（get_worker_output 的数据
// 来源）永不删除。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"
)

const (
	settingActivityRetentionDays = "activity_retention_days"
	defaultActivityRetentionDays = 0
	maxActivityRetentionDays     = 3650
)

func (s *Server) activityRetentionDays() int {
	return s.settingInt(settingActivityRetentionDays, defaultActivityRetentionDays, 0, maxActivityRetentionDays)
}

type activityRetentionStatus struct {
	Days       int   `json:"days"`
	Enabled    bool  `json:"enabled"`
	Cutoff     int64 `json:"cutoff"`
	Candidates int64 `json:"candidates"`
	Protected  int64 `json:"protected"`
	Deletable  int64 `json:"deletable"`
}

func (s *Server) activityRetentionStatus(ctx context.Context) (activityRetentionStatus, error) {
	st := activityRetentionStatus{Days: s.activityRetentionDays()}
	st.Enabled = st.Days > 0
	if !st.Enabled || s.m == nil || s.m.pg == nil {
		return st, nil
	}
	cutoff := time.Now().Add(-time.Duration(st.Days) * 24 * time.Hour)
	st.Cutoff = cutoff.Unix()
	stats, err := s.m.pg.ActivityRetentionPreview(ctx, cutoff)
	if err != nil {
		return st, err
	}
	st.Candidates, st.Protected, st.Deletable = stats.Candidates, stats.Protected, stats.Deletable
	return st, nil
}

func (s *Server) getActivityRetention(w http.ResponseWriter, r *http.Request) {
	if s.m == nil || s.m.pg == nil {
		writeErr(w, 503, "数据库未就绪")
		return
	}
	st, err := s.activityRetentionStatus(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, st)
}

type activityRetentionRunResult struct {
	DryRun     bool  `json:"dry_run"`
	Days       int   `json:"days"`
	Cutoff     int64 `json:"cutoff"`
	Candidates int64 `json:"candidates"`
	Protected  int64 `json:"protected"`
	Deletable  int64 `json:"deletable"`
	Deleted    int64 `json:"deleted,omitempty"`
}

// runActivityRetentionHandler 缺省 dry-run：真删必须由调用方显式传 dry_run=false。
func (s *Server) runActivityRetentionHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, 400, "请求格式错误")
			return
		}
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	res, err := s.runActivityRetentionLocked(r.Context(), dryRun)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) runActivityRetentionLocked(ctx context.Context, dryRun bool) (activityRetentionRunResult, error) {
	out := activityRetentionRunResult{DryRun: dryRun, Days: s.activityRetentionDays()}
	if s.m == nil || s.m.pg == nil {
		return out, fmt.Errorf("数据库未就绪")
	}
	if out.Days <= 0 {
		return out, fmt.Errorf("activity 留存策略未开启（activity_retention_days=0）")
	}
	cutoff := time.Now().Add(-time.Duration(out.Days) * 24 * time.Hour)
	out.Cutoff = cutoff.Unix()
	stats, err := s.m.pg.ActivityRetentionPreview(ctx, cutoff)
	if err != nil {
		return out, err
	}
	out.Candidates, out.Protected, out.Deletable = stats.Candidates, stats.Protected, stats.Deletable
	if dryRun {
		return out, nil
	}
	for {
		n, err := s.m.pg.PruneActivityBefore(ctx, cutoff, retentionBatchSize)
		if err != nil {
			return out, err
		}
		out.Deleted += n
		if n < int64(retentionBatchSize) {
			break
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
	}
	return out, nil
}

// runScheduledActivityRetention 由 runScheduledRetention 调用；未配置时零开销。
func (s *Server) runScheduledActivityRetention(ctx context.Context) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	if s.activityRetentionDays() <= 0 {
		return
	}
	res, err := s.runActivityRetentionLocked(ctx, false)
	if err != nil {
		log.Printf("[activity-retention] 自动清理失败: %v", err)
		return
	}
	if res.Deleted > 0 {
		log.Printf("[activity-retention] 已清理 %d 条旧 activity（保留 %d 天）", res.Deleted, res.Days)
	}
}
