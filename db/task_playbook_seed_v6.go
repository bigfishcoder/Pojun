package db

import (
	"database/sql"
	"errors"
	"fmt"
)

// v6：口径统一批次（覆盖刷新）。
//
// v1~v5 都是 insert-only：同名模板已存在就跳过。所以已经装过的库里，提示词
// 永远停在首发版本——把文案改成黑帽口径后，老库不会变。这一批按 nkey 覆盖：
//   - 新名字已存在 → 覆盖 name/description/goal
//   - 新名字不存在 → 插入
//   - legacy 名单里的旧名 → 删除（改名/合并前的残留）
//
// 代价：用户对同名内置模板的自定义修改会被本批覆盖。内置 Playbook 视为
// 随版本分发的资产，要保留自定义就换名字再存一份。

// legacyTaskPlaybookNames 是改名前的内置模板名，只用于本批清理。
// 精确匹配 nkey，不会误删用户自建的同题材模板。
var legacyTaskPlaybookNames = []string{
	// v1（改名前）
	"Playbook：Web 全流程渗透（医院/政企站点）",
	"Playbook：内网域渗透（拿立足点后向域推进）",
	"Playbook：APP 逆向 + API 渗透",
	"Playbook：纯侦察·资产盘点（不下钻利用）",
	// v2（改名前）
	"Playbook：微信小程序渗透（包→接口→越权→云开发）",
	// v4（改名前，含与 v5 支付模板重复而被合并的一条）
	"Playbook：API 安全全流程（REST/GraphQL/开放平台）",
	"Playbook：Java 中间件专项（Shiro/Fastjson/Log4j/Actuator）",
	"Playbook：云与 K8s 渗透（元数据/容器/控制面）",
	"Playbook：代码审计（白盒到可利用链）",
	"Playbook：支付与业务逻辑（金额/优惠券/竞态）",
	"Playbook：前端/JS 供应链与浏览器扩展",
	"Playbook：网络设备与 IoT/边缘",
	"Playbook：AI/LLM 应用安全",
	"Playbook：数据泄露取证与移交",
	"Playbook：SRC 报告验收与复测",
	"Playbook：境外博彩/黑灰产平台取证与评估",
}

// allBuiltinTaskPlaybooks 汇总各批最终态，供 v6 覆盖刷新使用。
func allBuiltinTaskPlaybooks() []builtinTaskPlaybook {
	out := make([]builtinTaskPlaybook, 0, 24)
	out = append(out, builtinTaskPlaybooks...)
	out = append(out, builtinTaskPlaybooksV2...)
	out = append(out, builtinTaskPlaybooksV4...)
	out = append(out, builtinTaskPlaybooksV5...)
	return out
}

func (d *DB) seedBuiltinTaskPlaybooksV6() error {
	const flag = "task_playbooks_v6"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	for _, name := range legacyTaskPlaybookNames {
		if _, err := d.Exec(`DELETE FROM task_templates WHERE nkey=$1`, taskTemplateNKey(name)); err != nil {
			return fmt.Errorf("playbook v6 清理旧模板 %q: %w", name, err)
		}
	}
	for _, pb := range allBuiltinTaskPlaybooks() {
		name, description, goal := pb.name, pb.description, pb.goal
		var id int64
		err := d.QueryRow(`SELECT id FROM task_templates WHERE nkey=$1`, taskTemplateNKey(name)).Scan(&id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, cerr := d.CreateTaskTemplate(TaskTemplateInput{Name: name, Description: description, Goal: goal})
			if cerr != nil && !errors.Is(cerr, ErrTaskTemplateNameConflict) {
				return fmt.Errorf("playbook v6 插入 %q: %w", name, cerr)
			}
		case err != nil:
			return fmt.Errorf("playbook v6 查询 %q: %w", name, err)
		default:
			if _, perr := d.PatchTaskTemplate(id, TaskTemplatePatch{Name: &name, Description: &description, Goal: &goal}); perr != nil {
				return fmt.Errorf("playbook v6 更新 %q: %w", name, perr)
			}
		}
	}
	return d.SetSetting(flag, "done")
}
