package server

import "fmt"

// evaluateAutoFinishForTask applies a task's round budget without changing the
// global idle/coverage policy. nil inherits, zero disables only the round cap.
// Explicit positive budgets remain effective when automatic finishing is off.
// Callers must reject negative overrides at the configuration boundary.
func evaluateAutoFinishForTask(round int64, idle int, active bool, coveragePct int, cfg autoFinishConfig, override *int) (reason, detail string, ok bool) {
	if override != nil {
		cfg.MaxRounds = *override
	}
	if !cfg.Enabled {
		if override == nil || cfg.MaxRounds <= 0 || round < int64(cfg.MaxRounds) {
			return "", "", false
		}
		return "auto_rounds", fmt.Sprintf("达到任务设置的规划轮数上限 %d", cfg.MaxRounds), true
	}
	reason, detail, ok = evaluateAutoFinish(round, idle, active, coveragePct, cfg)
	if ok && reason == "auto_rounds" && override != nil {
		detail = fmt.Sprintf("达到任务设置的规划轮数上限 %d", cfg.MaxRounds)
	}
	return
}
