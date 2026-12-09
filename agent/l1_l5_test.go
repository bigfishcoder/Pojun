package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chu0119/pojun/db"
)

// 目标反证：payload 里的 challenge 能被黑板/渲染层识别。
func TestGoalChallengeLine(t *testing.T) {
	raw := []byte(`{"text":"拿到域控","challenge":{"reason":"目标网段不存在域控，全部证据指向单机环境","evidence_ids":[3,5]}}`)
	line := formatGoalChallengeLine(raw, 40)
	if !strings.Contains(line, "存疑") || !strings.Contains(line, "域控") {
		t.Fatalf("目标存疑行渲染不对：%q", line)
	}
	if got := formatGoalChallengeLine([]byte(`{"text":"正常目标"}`), 40); got != "" {
		t.Fatalf("无 challenge 的目标不应有存疑后缀，得到 %q", got)
	}
	if reason, ok := goalChallenged(raw); !ok || !strings.Contains(reason, "域控") {
		t.Fatalf("goalChallenged 解析失败：ok=%v reason=%q", ok, reason)
	}
}

// 手法库：渲染 name + 适用条件，最多 3 条。
func TestRenderTechniqueBrief(t *testing.T) {
	nodes := []*db.Node{
		warNode(9, db.KindTechnique, "available", map[string]any{
			"name": "jwt-alg-none", "applicable_when": "JWT 使用非对称算法且服务端未校验 alg",
		}),
		warNode(8, db.KindTechnique, "available", map[string]any{
			"name": "actuator-heapdump", "applicable_when": "Spring Actuator 暴露且 heapdump 可下载",
		}),
	}
	out := renderTechniqueBriefFromNodes(nodes)
	joined := strings.Join(out, " | ")
	if !strings.Contains(joined, "jwt-alg-none") || !strings.Contains(joined, "Spring Actuator") {
		t.Fatalf("手法块渲染不对：%s", joined)
	}
}

// 脚本台账：save_script 的 sidecar 能被 scriptInventory 读出并按用途展示。
func TestScriptInventory(t *testing.T) {
	base := t.TempDir()
	runDir := filepath.Join(base, "tasks", "1", "i2")
	scriptsDir := filepath.Join(base, "tasks", "1", "shared", "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "login.sh"), []byte("#!/usr/bin/env bash\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"name":"login.sh","purpose":"目标站登录并保存 cookie","params":"--user --pass","lang":"bash"}`
	if err := os.WriteFile(filepath.Join(scriptsDir, "login.sh.meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := &ToolSet{runDir: runDir}
	inv := ts.scriptInventory(8)
	if len(inv) != 1 {
		t.Fatalf("脚本台账应有 1 条，实际 %d", len(inv))
	}
	if inv[0]["name"] != "login.sh" || !strings.Contains(inv[0]["purpose"].(string), "登录") {
		t.Fatalf("脚本台账字段不对：%+v", inv[0])
	}
}

// 方法层块进 P1：手法与根因/证伪同级。
func TestWarSituationTechniqueBlock(t *testing.T) {
	w := &warSituation{Techniques: []string{"#9 jwt-alg-none(未校验 alg)"}}
	p1 := w.renderP1(56)
	if !strings.Contains(p1, "手法:") || !strings.Contains(p1, "jwt-alg-none") {
		t.Fatalf("P1 应含手法块，实际：%s", p1)
	}
}
