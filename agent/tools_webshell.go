package agent

// WebShell 会话工具：把平台已有的 WebShell 台账接进 agent 工具面，并补上
// 会话级的文件读写与哨兵校验。
//
// 与内部版的差异（公开版补齐部分）：内部版的 SaveWebshell/ExecWebshell 依赖
// 专家体系；这里用同一张 webshells 台账 + 同一套 vault 模板存储，只把「谁能
// 调用」从管理员页面扩展到任务内 worker，并补 ReadFile/WriteFile。
//
// 权限模型：登记绑定当前任务，执行写审计，出口走 Manager 的统一代理链，
// 命令流量进流量库当证据。不在工具层另设「已授权」布尔位——那是页面侧的
// 交互约束，agent 侧的任务边界本身就是约束。
//
// 哨兵语义（借用 ymh session 包思路，重写实现）：每次执行把命令用一对随机
// marker 包起来，只截 marker 之间的内容作为 stdout。响应里找不到 marker 时
// 一律判为「马没执行/被 WAF 吞/是假回显」，返回带语义的错误，绝不把整页
// HTML 当命令输出交给模型——这是灰产目标上最常见的反制形态。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

// WebshellAgentSave 是 agent 登记一条 shell 的入参。
type WebshellAgentSave struct {
	TaskID       int64  `json:"task_id"`
	AssetID      int64  `json:"asset_id"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	Method       string `json:"method"`
	BodyTemplate string `json:"body_template"`
	Encoding     string `json:"encoding"`
	Kind         string `json:"kind"`
	Host         string `json:"host"`
	OS           string `json:"os"`
	Privilege    string `json:"privilege"`
	Path         string `json:"path"`
	Note         string `json:"note"`
	Secret       string `json:"secret"` // 加密马会话密钥（base64 32B）
	FindingID    int64  `json:"finding_id"`
	Authorized   bool   `json:"authorized"`
	Actor        string `json:"actor"`
}

// WebshellExecResult 是一次执行的清洗后结果。
type WebshellExecResult struct {
	ID       int64  `json:"id"`
	Status   int    `json:"status"`
	Stdout   string `json:"stdout"`
	Wrapped  bool   `json:"sentinel_ok"` // 哨兵命中=true；false 表示响应被污染
	Bytes    int    `json:"bytes"`
	Note     string `json:"note,omitempty"`
	RawHead  string `json:"raw_head,omitempty"` // 哨兵未命中时的原始前 400 字节，供排查
	Duration int64  `json:"duration_ms,omitempty"`
}

// WebshellFileChunk 是分块读的一页。
type WebshellFileChunk struct {
	ID       int64  `json:"id"`
	Path     string `json:"path"`
	Offset   int64  `json:"offset"`
	Data     string `json:"data"` // base64
	Size     int    `json:"size"`
	EOF      bool   `json:"eof"`
	Encoding string `json:"encoding"`
}

// WebshellProbeResult 是探活结果。
type WebshellProbeResult struct {
	ID       int64  `json:"id"`
	Alive    bool   `json:"alive"`
	Status   int    `json:"status"`
	Sentinel bool   `json:"sentinel_ok"`
	Detail   string `json:"detail,omitempty"`
}

// WebshellAgentInfo 是台账行的只读视图，不含模板与凭据。
type WebshellAgentInfo struct {
	ID         int64  `json:"id"`
	TaskID     int64  `json:"task_id"`
	AssetID    int64  `json:"asset_id,omitempty"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	Host       string `json:"host"`
	OS         string `json:"os"`
	Privilege  string `json:"privilege"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Authorized bool   `json:"authorized"`
	FindingID  int64  `json:"finding_id,omitempty"`
	Note       string `json:"note,omitempty"`
}

// WebshellAgentStore 由 server 侧实现（复用 webshells 台账与 vault）。
type WebshellAgentStore interface {
	WebshellAgentCreate(ctx context.Context, in WebshellAgentSave) (int64, error)
	WebshellAgentExec(ctx context.Context, id int64, command, actor string) (WebshellExecResult, error)
	WebshellAgentReadFile(ctx context.Context, id int64, path string, offset int64, length int, actor string) (WebshellFileChunk, error)
	WebshellAgentWriteFile(ctx context.Context, id int64, path string, data []byte, appendMode bool, actor string) (map[string]any, error)
	WebshellAgentProbe(ctx context.Context, id int64, actor string) (WebshellProbeResult, error)
	WebshellAgentList(ctx context.Context, taskID int64) ([]WebshellAgentInfo, error)
}

var webshellStore WebshellAgentStore

// SetWebshellAgentStore 由 server 启动时注入：nil 时全部工具返回「未启用」，
// 不产生任何行为变化。
func SetWebshellAgentStore(s WebshellAgentStore) { webshellStore = s }

func (t *ToolSet) wsUnavailable() (actool.Result, bool) {
	if webshellStore == nil {
		return actool.Errorf("WebShell 台账未启用（服务端未初始化凭据保险库或数据库）"), true
	}
	if t.taskID <= 0 {
		return actool.Errorf("该工具需要任务上下文"), true
	}
	return actool.Result{}, false
}

// wsSave 登记一条 agent 发现的 shell。
func (t *ToolSet) wsSave() actool.CoreTool {
	return writeTool("webshell_save",
		"把已拿到的 WebShell 登记进本任务台账（后续用 webshell_exec 执行、webshell_read_file/write_file 传文件、webshell_probe 探活）。"+
			"url 或 body_template 必须含 {cmd}（raw，按 form 值自动 urlencode）或 {b64}（base64，+ 号已转义）占位符之一；"+
			"GET 型马把占位符放 url 上，body_template 可空。"+
			"JSON body 或裸 body 用 {raw}（原样注入、不编码，转义由你保证）。"+
			"加密马（webshell_generate 生成）用 kind=phpenc/jspenc 登记，此时 body_template 留空由驱动接管。"+
			"返回台账 id。",
		obj(map[string]any{
			"url":           str("shell 地址（http/https 绝对地址），可含 {cmd} 或 {b64} 占位符"),
			"body_template": str("POST 体模板，含 {cmd} 或 {b64}；GET 型与加密马留空"),
			"method":        str("POST（默认）或 GET"),
			"encoding":      str("raw（默认，替换 {cmd}）或 base64（替换 {b64}）"),
			"kind":          str("类型：php/jsp/aspx/phpenc/jspenc"),
			"host":          str("目标主机名或 IP，留空从 url 解析"),
			"os":            str("目标系统：linux/windows"),
			"privilege":     str("权限：www-data/root/system 等"),
			"path":          str("落地路径，如 /upload/x.php"),
			"name":          str("别名，留空用 url"),
			"note":          str("备注"),
			"secret":        str("加密马的会话密钥（webshell_generate 的 key_b64）；明文马留空"),
			"asset_id":      idp("关联资产 id（可选）"),
			"finding_id":    idp("关联漏洞 id（可选）"),
		}, "url"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			var a WebshellAgentSave
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.URL) == "" {
				return actool.Errorf("url 必填"), nil
			}
			a.TaskID = t.taskID
			a.Actor = "agent"
			id, err := webshellStore.WebshellAgentCreate(ctx, a)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(map[string]any{"id": id, "note": "已登记；后续用 webshell_exec 执行"})
		})
}

// wsExec 在指定 shell 上执行命令。
func (t *ToolSet) wsExec() actool.CoreTool {
	return writeTool("webshell_exec",
		"在已登记的 WebShell 上执行一条命令，返回哨兵清洗后的 stdout（不含页面噪声）。"+
			"sentinel_ok=false 表示响应里没有执行标记——马被删/被 WAF 吞/是假回显，此时 stdout 为空且附原始前 400 字节供判断。"+
			"命令里含复杂引号时直接写，服务端会做 base64 落盘规避；不要自己拼多层转义。",
		obj(map[string]any{
			"id":      idp("台账 id（webshell_list 或 webshell_save 返回）"),
			"command": str("要执行的命令，如 id / whoami / cat /etc/passwd"),
			"timeout": intp("超时秒数，默认 30，上限 120"),
		}, "id", "command"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			var a struct {
				ID      int64  `json:"id"`
				Command string `json:"command"`
			}
			_ = json.Unmarshal(in, &a)
			if a.ID <= 0 || strings.TrimSpace(a.Command) == "" {
				return actool.Errorf("id 与 command 必填"), nil
			}
			res, err := webshellStore.WebshellAgentExec(ctx, a.ID, a.Command, "agent")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(res)
		})
}

// wsReadFile 分块读目标文件。
func (t *ToolSet) wsReadFile() actool.CoreTool {
	return writeTool("webshell_read_file",
		"通过 WebShell 分块读取目标文件，返回 base64 与是否 EOF。"+
			"大文件按 length 分页（默认 32768 字节，上限 262144），用返回的 next_offset 续读。"+
			"优先用目标上的 base64/dd 实现；不可用时降级为 head/tail 拼接并明确告知。",
		obj(map[string]any{
			"id":      idp("台账 id"),
			"path":    str("目标文件绝对路径"),
			"offset":  intp("起始字节偏移，默认 0"),
			"length":  intp("本次读取字节数，默认 32768，上限 262144"),
			"timeout": intp("超时秒数，默认 60"),
		}, "id", "path"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			var a struct {
				ID     int64  `json:"id"`
				Path   string `json:"path"`
				Offset int64  `json:"offset"`
				Length int    `json:"length"`
			}
			_ = json.Unmarshal(in, &a)
			if a.ID <= 0 || strings.TrimSpace(a.Path) == "" {
				return actool.Errorf("id 与 path 必填"), nil
			}
			chunk, err := webshellStore.WebshellAgentReadFile(ctx, a.ID, a.Path, a.Offset, a.Length, "agent")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			next := chunk.Offset + int64(chunk.Size)
			return jsonResult(map[string]any{
				"id": chunk.ID, "path": chunk.Path, "offset": chunk.Offset,
				"data": chunk.Data, "size": chunk.Size, "eof": chunk.EOF,
				"next_offset": next, "encoding": chunk.Encoding,
			})
		})
}

// wsWriteFile 分块写目标文件。
func (t *ToolSet) wsWriteFile() actool.CoreTool {
	return writeTool("webshell_write_file",
		"通过 WebShell 向目标写文件（二进制安全，base64 传输）。"+
			"data_b64 是 base64 编码后的内容；分块时首次 append=false，后续 append=true。"+
			"单次建议不超过 256KB。写入后建议用 webshell_read_file 回读校验 sha256 或前 64 字节。",
		obj(map[string]any{
			"id":       idp("台账 id"),
			"path":     str("目标文件绝对路径"),
			"data_b64": str("base64 编码的内容"),
			"append":   map[string]any{"type": "boolean", "description": "true=追加，false=覆盖（默认）"},
			"timeout":  intp("超时秒数，默认 60"),
		}, "id", "path", "data_b64"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			var a struct {
				ID      int64  `json:"id"`
				Path    string `json:"path"`
				DataB64 string `json:"data_b64"`
				Append  bool   `json:"append"`
			}
			_ = json.Unmarshal(in, &a)
			if a.ID <= 0 || strings.TrimSpace(a.Path) == "" || a.DataB64 == "" {
				return actool.Errorf("id / path / data_b64 必填"), nil
			}
			raw, err := decodeB64Loose(a.DataB64)
			if err != nil {
				return actool.Errorf("data_b64 不是合法 base64: " + err.Error()), nil
			}
			out, err := webshellStore.WebshellAgentWriteFile(ctx, a.ID, a.Path, raw, a.Append, "agent")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(out)
		})
}

// wsProbe 探活。
func (t *ToolSet) wsProbe() actool.CoreTool {
	return readTool("webshell_probe",
		"探活一条 WebShell：发一条无害哨兵命令，判定马是否仍然可用。"+
			"与页面探活口径一致——只有哨兵命中才算 alive，200 落到 404 页或 WAF 拦截页判为假活。",
		obj(map[string]any{"id": idp("台账 id")}, "id"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			var a struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(in, &a)
			if a.ID <= 0 {
				return actool.Errorf("id 必填"), nil
			}
			res, err := webshellStore.WebshellAgentProbe(ctx, a.ID, "agent")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(res)
		})
}

// wsList 列本任务台账。
func (t *ToolSet) wsList() actool.CoreTool {
	return readTool("webshell_list",
		"列出本任务已登记的 WebShell（不含模板与凭据）。执行或传文件前先用它拿 id。",
		obj(map[string]any{}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if r, bad := t.wsUnavailable(); bad {
				return r, nil
			}
			rows, err := webshellStore.WebshellAgentList(ctx, t.taskID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(map[string]any{"count": len(rows), "webshells": rows})
		})
}

// WebshellTools 返回 WebShell 会话工具集，供 WorkerTools/MainAgentTools 装配。
func (t *ToolSet) WebshellTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.wsSave(), t.wsExec(), t.wsReadFile(), t.wsWriteFile(), t.wsProbe(), t.wsList(),
	}
}

// decodeB64Loose 容忍换行/空白与缺失 padding 的 base64。
func decodeB64Loose(s string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t', ' ':
			return -1
		}
		return r
	}, s)
	if strings.HasPrefix(clean, "base64,") {
		clean = clean[len("base64,"):]
	}
	for len(clean)%4 != 0 {
		clean += "="
	}
	return base64.StdEncoding.DecodeString(clean)
}
