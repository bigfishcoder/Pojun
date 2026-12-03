package db

import (
	"strings"
	"testing"
)

// ensureCleanPlaybookDB 是共享库守卫。
//
// 这组测试需要「干净批次」——它会删掉库里全部 Playbook 再按批次重插。
// 如果连着生产库跑 go test，用户的模板会被一起删掉，而且已 done 的老批次
// 不会重插（v4 的 11 个模板就是这样丢的）。有真实任务数据时直接跳过，
// 要用完整覆盖请另起一个空库。
func ensureCleanPlaybookDB(t *testing.T, d *DB) {
	t.Helper()
	var tasks, tpls int
	if err := d.QueryRow(`SELECT count(*) FROM tasks`).Scan(&tasks); err != nil {
		t.Skipf("查询 tasks 失败: %v", err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM task_templates`).Scan(&tpls); err != nil {
		t.Skipf("查询 task_templates 失败: %v", err)
	}
	// 光看 tasks 不够：任务被清空、模板还在的库照样会被这组测试删光模板，
	// 而且已 done 的批次不会重插。有任意模板就当成真实库。
	if tasks > 0 || tpls > 0 {
		t.Skip("共享库里有真实任务或模板数据，跳过破坏性 Playbook 种子测试（请用独立测试库）")
	}
}

// v0.4.60：内置任务 Playbook 种子——各批模板入库、幂等、可检索。
func TestSeedBuiltinTaskPlaybooks(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	ensureCleanPlaybookDB(t, d)
	// 干净批次：清掉本测试的历史种子标记与同名模板（共享测试库）。
	_, _ = d.Exec(`DELETE FROM task_templates WHERE name LIKE 'Playbook：%'`)
	_, _ = d.Exec(`DELETE FROM settings WHERE key IN ('task_playbooks_v1','task_playbooks_v2','task_playbooks_v4','task_playbooks_v5','task_playbooks_v6')`)

	if err := d.seedBuiltinTaskPlaybooks(); err != nil {
		t.Fatalf("seed v1: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV2(); err != nil {
		t.Fatalf("seed v2: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV4(); err != nil {
		t.Fatalf("seed v4: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV5(); err != nil {
		t.Fatalf("seed v5: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV6(); err != nil {
		t.Fatalf("seed v6: %v", err)
	}
	list, err := d.ListTaskTemplates()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, tpl := range list {
		if strings.HasPrefix(tpl.Name, "Playbook：") {
			count++
			if !strings.Contains(tpl.Goal, "【作战流程") && !strings.Contains(tpl.Goal, "【工作流") && !strings.Contains(tpl.Goal, "【产出】") {
				t.Errorf("playbook %q 缺少结构化工作流段", tpl.Name)
			}
		}
	}
	want := len(allBuiltinTaskPlaybooks())
	if count != want {
		t.Fatalf("playbook 数=%d want %d", count, want)
	}
	// 幂等：再跑一次不新增、不报错（flag 已 done）。
	before := len(list)
	if err := d.seedBuiltinTaskPlaybooks(); err != nil {
		t.Fatalf("second seed v1: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV2(); err != nil {
		t.Fatalf("second seed v2: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV4(); err != nil {
		t.Fatalf("second seed v4: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV5(); err != nil {
		t.Fatalf("second seed v5: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV6(); err != nil {
		t.Fatalf("second seed v6: %v", err)
	}
	after, _ := d.ListTaskTemplates()
	if len(after) != before {
		t.Fatalf("重复种子不应新增：before=%d after=%d", before, len(after))
	}
}

// 老库迁移：v1 已 done 时，后续批次仍必须插入（这是第一批 flag 设计的已知坑）。
func TestSeedBuiltinTaskPlaybooksV2OnOldDB(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	ensureCleanPlaybookDB(t, d)
	_, _ = d.Exec(`DELETE FROM task_templates WHERE name LIKE 'Playbook：%'`)
	_, _ = d.Exec(`DELETE FROM settings WHERE key IN ('task_playbooks_v1','task_playbooks_v2','task_playbooks_v4','task_playbooks_v5')`)
	// 模拟老库：v1 已执行完毕，v2 从未执行。
	if _, err := d.Exec(`INSERT INTO settings(key,value) VALUES ('task_playbooks_v1','done') ON CONFLICT (key) DO UPDATE SET value='done'`); err != nil {
		t.Fatalf("set v1 done: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooks(); err != nil {
		t.Fatalf("seed v1: %v", err)
	}
	if err := d.seedBuiltinTaskPlaybooksV2(); err != nil {
		t.Fatalf("seed v2: %v", err)
	}
	list, err := d.ListTaskTemplates()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tpl := range list {
		if strings.Contains(tpl.Name, "微信小程序") {
			found = true
		}
	}
	if !found {
		t.Fatalf("v2 模板未插入（v1=done 不应阻塞 v2）")
	}
}
