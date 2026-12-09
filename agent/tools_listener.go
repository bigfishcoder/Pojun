package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/chu0119/pojun/listener"

	actool "github.com/Autumn-27/norma/tool"
)

// 回连接收器工具（红队杀伤链的 C2 前置）：接住反弹 shell / OOB 回连并留证。
// 设计边界见 listener 包注释——本工具集只管「接住 + 看到会话」，交互式 shell
// 由 agent 用 Bash 里的 nc/socat 自行完成。
//
// 审批语义：启停走拦截规则「[内置] 启停回连接收器」（ask，人工确认——开放
// 本机端口是平台能力边界变更）；查询会话是只读操作不走拦截。

var listenerMgr *listener.Manager

// listenerTask 记录「监听器名 → 所属任务 id」，供回连回调把会话事件送回正确的
// 任务探索图。listener_start 在 worker/planner 里调用，两者都带 taskID。
var (
	listenerTaskMu sync.Mutex
	listenerTask   = map[string]int64{}
	// listenerSessionNotifier 由 server 注入：把「回连已建立」写进任务探索图并
	// 唤醒 planner。nil = 只记录不通知（测试/未接线）。
	listenerSessionNotifier func(taskID int64, name string, s listener.Session)
)

// SetListenerSessionNotifier wires the server-side handler for captured callbacks.
func SetListenerSessionNotifier(fn func(taskID int64, name string, s listener.Session)) {
	listenerSessionNotifier = fn
}

// ConnectBack 是给 agent 的回连参数（payload 的 LHOST/LPORT）。
type ConnectBack struct {
	Mode  string `json:"mode"`
	LHOST string `json:"lhost"`
	LPORT int    `json:"lport"`
	Via   string `json:"via,omitempty"`
}

// connectBackFn 由 server 注入：把监听端口解析成目标应连的地址
// （direct=本机网卡；ssh/manual=公网中转）。nil=未注入（回落 127.0.0.1）。
var connectBackFn func(port int) ConnectBack

// SetConnectBackResolver wires the C2 egress resolver.
func SetConnectBackResolver(fn func(port int) ConnectBack) { connectBackFn = fn }

// resolveConnectBack 解析回连地址；无注入时用保守回退。
func resolveConnectBack(port int) ConnectBack {
	if connectBackFn != nil {
		return connectBackFn(port)
	}
	return ConnectBack{Mode: "direct", LHOST: "127.0.0.1", LPORT: port,
		Via: "未配置 C2 出口，回退 127.0.0.1（同机测试才可达）"}
}

// SetListenerManager wires the process-wide callback-listener manager.
func SetListenerManager(m *listener.Manager) {
	listenerMgr = m
	if m == nil {
		return
	}
	// 回连捕获 → 查监听器所属任务 → 交给 server 写 fact/登记原语/唤醒 planner。
	m.SetOnSession(func(name string, s listener.Session) {
		listenerTaskMu.Lock()
		taskID := listenerTask[name]
		listenerTaskMu.Unlock()
		if taskID > 0 && listenerSessionNotifier != nil {
			listenerSessionNotifier(taskID, name, s)
		}
	})
}

func listenerUnavailable() (actool.Result, bool) {
	if listenerMgr == nil {
		return actool.Errorf("回连接收器未启用（服务端未初始化）"), true
	}
	return actool.Result{}, false
}

// listenerStart 起一个监听器（ask 门在拦截规则层）。
func (t *ToolSet) listenerStart() actool.CoreTool {
	return writeTool(
		"listener_start",
		"启动一个【TCP 回连接收器】：在本机开放端口接住反弹 shell / OOB 回连，记录每个会话的来源、时间与捕获内容（前 64KB）。适合：拿到 RCE 后先起监听再触发回连、OOB 盲注验证、多会话归集。端口限 1024-65535。交互式 shell 请配合 Bash 里的 nc/socat 使用（本工具只负责接住与留证）。",
		obj(map[string]any{
			"name": str("监听器名称（字母数字-_.，全局唯一），如 task1-shell"),
			"port": intp("监听端口（1024-65535），如 4444"),
		}, "name", "port"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if r, un := listenerUnavailable(); un {
				return r, nil
			}
			var a struct {
				Name string `json:"name"`
				Port int    `json:"port"`
			}
			_ = json.Unmarshal(in, &a)
			l, err := listenerMgr.Start(strings.TrimSpace(a.Name), a.Port)
			if err != nil {
				return actool.Errorf("启动失败: " + err.Error()), nil
			}
			// 记录归属任务：回连回调据此把会话事件送回本任务的探索图。
			listenerTaskMu.Lock()
			listenerTask[l.Name] = t.taskID
			listenerTaskMu.Unlock()
			cb := resolveConnectBack(l.Port)
			return jsonResult(map[string]any{
				"name":         l.Name,
				"port":         l.Port,
				"started_at":   l.StartedAt,
				"connect_back": cb,
				"note": "监听已启动。触发目标回连时 LHOST=" + cb.LHOST +
					"、LPORT=" + fmt.Sprint(cb.LPORT) +
					"（以此为准，勿用本机地址）；回连后用 listener_sessions 查看会话；交互式操作用 Bash 的 nc/socat 连本机端口。",
			})
		},
	)
}

// listenerStop 停监听器并带走最终会话快照。
func (t *ToolSet) listenerStop() actool.CoreTool {
	return writeTool(
		"listener_stop",
		"停止一个回连接收器，返回其全部会话记录（来源/时间/捕获内容）——收尾归档或换端口时用。",
		obj(map[string]any{
			"name": str("要停止的监听器名称"),
		}, "name"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if r, un := listenerUnavailable(); un {
				return r, nil
			}
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(in, &a)
			sessions, err := listenerMgr.Stop(strings.TrimSpace(a.Name))
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			listenerTaskMu.Lock()
			delete(listenerTask, strings.TrimSpace(a.Name))
			listenerTaskMu.Unlock()
			return jsonResult(map[string]any{
				"stopped":  a.Name,
				"sessions": sessions,
			})
		},
	)
}

// listenerSessions 查看监听器捕获的会话（只读）。
func (t *ToolSet) listenerSessions() actool.CoreTool {
	return readTool(
		"listener_sessions",
		"查看回连接收器捕获的会话列表：每个回连的来源 IP:端口、连接时间、字节量与捕获内容预览。拿到会话后可继续用 Bash 深入（如 socat/nc 接管），并把关键内容作为证据上报。",
		obj(map[string]any{
			"name": str("监听器名称"),
		}, "name"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if r, un := listenerUnavailable(); un {
				return r, nil
			}
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(in, &a)
			sessions, ok := listenerMgr.Get(strings.TrimSpace(a.Name))
			if !ok {
				return actool.Errorf(fmt.Sprintf("监听器 %q 不存在（用 listener_start 先启动）", a.Name)), nil
			}
			return jsonResult(map[string]any{
				"name":     a.Name,
				"sessions": sessions,
				"note":     "preview 是每个会话捕获的前 64KB；交互式接管用 Bash nc/socat 连本机端口",
			})
		},
	)
}

// listenerExec 向捕获的会话发送命令并读取新增输出（反弹 shell 交互）。
func (t *ToolSet) listenerExec() actool.CoreTool {
	return writeTool(
		"listener_exec",
		"向回连接收器捕获的某个会话发送命令并读取新增输出（反弹 shell 交互）。先 listener_sessions 拿会话 id；本工具自动补换行、等待 wait_ms 后返回这段时间的新增输出。适合：反弹 shell 里跑 id/whoami/ip addr 等侦察命令。命令无回显时可能是非交互 shell，试 bash -i 或 python pty 升级。",
		obj(map[string]any{
			"name":       str("监听器名称"),
			"session_id": str("会话 id（listener_sessions 返回的 id）"),
			"command":    str("要执行的命令（自动补换行）"),
			"wait_ms":    intp("等待输出的毫秒数，默认 2000，最大 10000"),
		}, "name", "session_id", "command"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if r, un := listenerUnavailable(); un {
				return r, nil
			}
			var a struct {
				Name      string `json:"name"`
				SessionID string `json:"session_id"`
				Command   string `json:"command"`
				WaitMS    int    `json:"wait_ms"`
			}
			_ = json.Unmarshal(in, &a)
			name := strings.TrimSpace(a.Name)
			sid := strings.TrimSpace(a.SessionID)
			cmd := strings.TrimSpace(a.Command)
			if cmd == "" {
				return actool.Errorf("command 不能为空"), nil
			}
			wait := a.WaitMS
			if wait <= 0 {
				wait = 2000
			}
			if wait > 10000 {
				wait = 10000
			}
			start, err := listenerMgr.OutputOffset(name, sid)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if _, err := listenerMgr.Send(name, sid, []byte(cmd+"\n")); err != nil {
				return actool.Errorf("发送失败: " + err.Error()), nil
			}
			deadline := time.Now().Add(time.Duration(wait) * time.Millisecond)
			// 输出上限：目标可能返回大文件/大目录列表，全量塞进对话会烧爆 token。
			// 截断后提示用 webshell_read_file 或分页命令取剩余部分。
			const maxExecOutput = 64 * 1024
			var out []byte
			truncated := false
			for time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
				data, next, err := listenerMgr.ReadOutput(name, sid, start)
				if err != nil {
					break
				}
				if len(data) > 0 {
					if len(out) < maxExecOutput {
						take := len(data)
						if len(out)+take > maxExecOutput {
							take = maxExecOutput - len(out)
							truncated = true
						}
						out = append(out, data[:take]...)
					} else {
						truncated = true
					}
					start = next
				}
			}
			note := "output 是发送命令后 wait_ms 内的新增输出；命令无回显时可能是非交互 shell（试 bash -i 或 python pty 升级）。"
			if truncated {
				note += " 输出超过 64KB 已截断，剩余部分用分页命令（head/tail/sed -n）或 webshell_read_file 取。"
			}
			return jsonResult(map[string]any{
				"name":       name,
				"session_id": sid,
				"command":    cmd,
				"output":     string(out),
				"bytes":      len(out),
				"truncated":  truncated,
				"note":       note,
			})
		},
	)
}
