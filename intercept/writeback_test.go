package intercept

import "testing"

// TestWriteBackToolsBypassRules pins which tools skip rule matching.
//
// The write-back tools carry descriptive text (evidence notes, fact summaries,
// report bodies) that necessarily contains attack terminology and command
// fragments — that is the content being recorded. Scanning them only blocks
// evidence: a real save_evidence call whose note read「滑块验证码程序化破解的完整
// 实测记录」was denied, so the worker never got an artifact id and the report
// lost its proof.
func TestWriteBackToolsBypassRules(t *testing.T) {
	mustBypass := []string{
		"save_evidence", "record_fact", "report_finding", "insert_assets",
		"add_intent", "set_goals", "prove_goal", "add_hint", "add_task_scope",
		"retire_intent", "steer_work", "kill_work", "manage_attack_tree",
		"register_primitive", "update_finding_report", "bind_finding_traffic",
	}
	for _, name := range mustBypass {
		if !writeBackTools[name] {
			t.Errorf("%s must bypass intercept rules (its input is descriptive text)", name)
		}
	}
	// 这些必须继续受规则约束：goal_met 有专门的收官研判规则；save_script /
	// poc_scaffold 产出可执行物；Bash 是真正的执行面。
	mustNotBypass := []string{
		"goal_met", "Bash", "save_script", "poc_scaffold",
		"listener_start", "c2_payload", "shell_open",
	}
	for _, name := range mustNotBypass {
		if writeBackTools[name] {
			t.Errorf("%s must NOT bypass intercept rules", name)
		}
	}
}
