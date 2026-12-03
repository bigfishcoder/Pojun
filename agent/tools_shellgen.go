package agent

// WebShell 生成器工具：明文多变体马 + 加密马。
//
// 生成的马体交给 agent 自己投递（通过已有上传漏洞、webshell_write_file、
// stage 投递等），不在这里自动上传——投递路径依赖目标的具体弱点，工具层
// 不该猜。
//
// 生成即登记提示：返回值里带 register 字段，是可直接照抄的 webshell_save
// 调用形态。模型常把参数名抄错，给现成的比让它自己拼更省往返。

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/shellgen"
)

// wsGenerate 生成马体。
func (t *ToolSet) wsGenerate() actool.CoreTool {
	return writeTool("webshell_generate",
		"生成 WebShell 马体（明文多变体 / 加密马）。"+
			"明文马：lang=php/jsp/aspx，直接配 {cmd} 模板用，函数名/参数名/变量名全随机，注释全部剥离。"+
			"PHP 的 dynamic/callback 变体是双参数动态马：马体里不含任何执行函数字面量，函数名由请求参数给，"+
			"静态查杀与危险函数名规则都摸不到，登记时 body_template 的第一个参数写 system/passthru 等。"+
			"加密马：lang=php/jsp + encrypted=true，AES-256-GCM 会话加密、随机填充帧、无表单字段，"+
			"请求体是 base64 裸流、Content-Type 用 text/plain 伪装，静态特征最小；登记时必须带 secret（返回的 key_b64），平台驱动自动接管通信。"+
			"返回 content（马体全文）、filename（建议文件名）、param（明文马参数名）、register（可直接照抄的登记调用）。",
		obj(map[string]any{
			"lang":      str("php / jsp / aspx"),
			"variant":   str("明文 PHP 变体：system（默认）/exec/shell_exec/passthru/popen/proc_open/backtick/dynamic/callback"),
			"b64":       map[string]any{"type": "boolean", "description": "明文马参数值走 base64（登记时 encoding=base64）；命令含 & 空格 引号 时必须开"},
			"obfuscate": map[string]any{"type": "boolean", "description": "拆函数名/密钥字面量躲静态特征，默认 true"},
			"encrypted": map[string]any{"type": "boolean", "description": "生成加密马（需平台驱动，登记带 secret）"},
			"note":      str("备注（写进返回体，便于台账对照）"),
		}, "lang"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Lang      string `json:"lang"`
				Variant   string `json:"variant"`
				B64       bool   `json:"b64"`
				Obfuscate *bool  `json:"obfuscate"`
				Encrypted bool   `json:"encrypted"`
				Note      string `json:"note"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.Lang) == "" {
				return actool.Errorf("lang 必填"), nil
			}
			obf := true
			if a.Obfuscate != nil {
				obf = *a.Obfuscate
			}
			var g *shellgen.Generated
			var err error
			if a.Encrypted {
				g, err = shellgen.GenerateEnc(a.Lang, obf)
			} else {
				g, err = shellgen.GeneratePlain(a.Lang, a.Variant, a.B64, obf)
			}
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if a.Note != "" {
				g.Note = strings.TrimSpace(g.Note + " | " + a.Note)
			}
			return jsonResult(g)
		})
}

// ShellgenTools 返回生成器工具集。
func (t *ToolSet) ShellgenTools() []actool.CoreTool {
	return []actool.CoreTool{t.wsGenerate()}
}
