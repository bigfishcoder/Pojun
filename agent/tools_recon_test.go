package agent

// 源站回溯与提权判定两个工具的注册锁：AGENTS.md「工具实现了必须注册」——
// 历史上 listener / list_worker_traces 都栽过「实现了没进清单」，
// 这里对三张清单 + 工具目录种子各加一条断言。

import (
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func hasToolNamed(list []actool.CoreTool, name string) bool {
	for _, c := range list {
		if c.Name() == name {
			return true
		}
	}
	return false
}

func TestReconJudgmentToolsRegisteredInAllToolSets(t *testing.T) {
	ts := NewToolSet(nil, "")
	for _, name := range []string{"origin_unmask", "priv_escalation_plan"} {
		if !hasToolNamed(ts.WorkerTools(), name) {
			t.Errorf("worker 工具集里没有 %s", name)
		}
		if !hasToolNamed(ts.PlannerTools(), name) {
			t.Errorf("planner 工具集里没有 %s", name)
		}
		if !hasToolNamed(ts.MainAgentTools(), name) {
			t.Errorf("mainagent 工具集里没有 %s", name)
		}
	}
}

func TestReconJudgmentToolsSeededInCatalog(t *testing.T) {
	byKey := map[string]bool{}
	for _, s := range BuiltinToolSeeds() {
		byKey[s.Key] = true
	}
	for _, name := range []string{"origin_unmask", "priv_escalation_plan"} {
		if !byKey[name] {
			t.Fatalf("%s 未进入 BuiltinToolSeeds——工具目录将无法绑定到 agent", name)
		}
	}
}

// 两个判定器都是只读工具（不能落成 writeTool，否则会被调度串行化）。
func TestReconJudgmentToolsAreReadOnly(t *testing.T) {
	ts := NewToolSet(nil, "")
	for _, c := range append(append(ts.WorkerTools(), ts.PlannerTools()...), ts.MainAgentTools()...) {
		if c.Name() == "origin_unmask" || c.Name() == "priv_escalation_plan" {
			if !c.IsReadOnly(nil) {
				t.Fatalf("%s 应为只读工具", c.Name())
			}
		}
	}
}