package server

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/chu0119/pojun/db"
)

// 批量建任务（S2 下放自内部版 908b1eee）：一次提交多个目标描述，逐个创建并走与
// 单任务相同的 launchTask（seed/目标分解/并发排队）。单条失败不影响其他条目，
// 单次上限 50。响应永远 200，逐条带 id 或 error，由调用方汇总提示。
func (s *Server) createTasksBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []struct {
			Description string `json:"description"`
			Goal        string `json:"goal"`
			Name        string `json:"name"`
		} `json:"items"`
		SharedGoal     string `json:"shared_goal"`
		LLMProfileID   *int64 `json:"llm_profile_id"`
		Autopilot      *bool  `json:"autopilot"`
		TimeoutSeconds int    `json:"timeout_seconds"`
		MaxRounds      *int   `json:"max_rounds"` // 任务级规划轮数上限;省略/null=沿用系统设置,0=不限
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if len(req.Items) == 0 {
		writeErr(w, 400, "items 不能为空")
		return
	}
	if len(req.Items) > 50 {
		writeErr(w, 400, "单次最多 50 个任务")
		return
	}
	if req.MaxRounds != nil && (*req.MaxRounds < 0 || *req.MaxRounds > db.MaxTaskRoundsLimit) {
		writeErr(w, 400, "规划轮数上限必须在 0–500 之间（0=不限）")
		return
	}
	var profiles []int64
	if req.LLMProfileID != nil {
		profiles = []int64{*req.LLMProfileID}
	}
	if err := s.validateTaskProfileIDs(profiles); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	timeout := req.TimeoutSeconds
	if timeout < 0 {
		timeout = 0
	}
	type itemResult struct {
		Index int    `json:"index"`
		ID    string `json:"id,omitempty"`
		Error string `json:"error,omitempty"`
	}
	results := make([]itemResult, 0, len(req.Items))
	// 批量任务不暴露覆盖度开关，统一按单任务创建的缺省（开）处理。
	batchCoverageOn := true
	for i, it := range req.Items {
		desc := strings.TrimSpace(it.Description)
		if desc == "" {
			results = append(results, itemResult{Index: i, Error: "description 不能为空"})
			continue
		}
		goal := strings.TrimSpace(it.Goal)
		if goal == "" {
			goal = strings.TrimSpace(req.SharedGoal)
		}
		if goal == "" {
			results = append(results, itemResult{Index: i, Error: "goal / shared_goal 至少给一个"})
			continue
		}
		t, err := s.m.CreateTaskWithOptions(desc, goal, db.TaskCreateOptions{
			Name: strings.TrimSpace(it.Name), LLMProfileIDs: profiles,
			TimeoutSeconds: timeout,
			MaxRounds:      req.MaxRounds,
			// 显式置 true：否则 opts.CoverageEnabled==nil 时批量任务与单任务创建口径不一致
			// （单任务走的是 req.CoverageEnabled 的缺省 true），批量建出来的任务会静默关掉覆盖度。
			CoverageEnabled: &batchCoverageOn,
		})
		if err != nil {
			msg := err.Error()
			if errors.Is(err, db.ErrTaskCategoryInvalid) || errors.Is(err, db.ErrTaskCategoryNotFound) {
				msg = "任务分类不存在或无效"
			}
			results = append(results, itemResult{Index: i, Error: msg})
			continue
		}
		// 与单任务创建同一条建后链：峰谷高峰期自动 peak_hold → launchTask
		// （seed + 后台目标分解 + 引擎排队）→ 可选立即开启自主推进。
		s.applyPeakHoldToNewTask(t.ID)
		s.launchTask(t, desc+" "+goal, false)
		if req.Autopilot != nil && *req.Autopilot {
			if _, err := s.m.SetTaskAutopilot(t.ID, true); err != nil {
				log.Printf("[tasks-batch] #%s 开启自主推进失败: %v", t.ID, err)
			}
		}
		log.Printf("[task] 批量新建任务 #%s «%s» 目标: %s", t.ID, desc, goal)
		results = append(results, itemResult{Index: i, ID: t.ID})
	}
	ok := 0
	for _, r := range results {
		if r.ID != "" {
			ok++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": results, "created": ok, "total": len(results)})
}
