// 回连接收器 REST API：列出/启动/停止/查会话。授权面与全部业务 API 一致
// （JWT）；启停的 agent 侧审批由拦截规则「[内置] 启停回连接收器」（ask）负责。
package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/chu0119/pojun/agent"
	"github.com/chu0119/pojun/db"
	"github.com/chu0119/pojun/listener"
)

type listenerView struct {
	Name      string             `json:"name"`
	Port      int                `json:"port"`
	StartedAt string             `json:"started_at"`
	Sessions  []listener.Session `json:"sessions"`
}

// GET /api/listeners — 全部运行中的监听器（含各自会话快照）。
func (s *Server) listenerList(w http.ResponseWriter, r *http.Request) {
	if s.listeners == nil {
		writeJSON(w, 200, map[string]any{"listeners": []listenerView{}})
		return
	}
	out := []listenerView{}
	for _, l := range s.listeners.List() {
		out = append(out, listenerView{
			Name:      l.Name,
			Port:      l.Port,
			StartedAt: l.StartedAt.UTC().Format("2006-01-02T15:04:05Z"),
			Sessions:  l.Snapshot(),
		})
	}
	writeJSON(w, 200, map[string]any{"listeners": out})
}

// POST /api/listeners — 启动 {"name","port"}。
func (s *Server) listenerStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Port int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad json: "+err.Error())
		return
	}
	if s.listeners == nil {
		writeErr(w, 503, "回连接收器未初始化")
		return
	}
	l, err := s.listeners.Start(strings.TrimSpace(req.Name), req.Port)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// ssh 中继模式：为该监听器托管一条 SSH 反向隧道（失败不回滚监听——
	// 本机端口已在收，隧道可后续修；错误随响应带出）。
	cb := s.ResolveConnectBack(l.Port)
	if s.c2RelayConfig().Mode == "ssh" {
		if terr := s.startRelayTunnel(l.Name, l.Port); terr != nil {
			cb.Via = "中继隧道建立失败: " + terr.Error()
		}
	}
	writeJSON(w, 200, map[string]any{
		"name": l.Name, "port": l.Port, "started_at": l.StartedAt.UTC().Format("2006-01-02T15:04:05Z"),
		"connect_back": cb,
	})
}

// GET /api/listeners/{name} — 会话快照。
func (s *Server) listenerSessions(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.listeners == nil {
		writeErr(w, 503, "回连接收器未初始化")
		return
	}
	sessions, ok := s.listeners.Get(name)
	if !ok {
		writeErr(w, 404, "监听器不存在: "+name)
		return
	}
	writeJSON(w, 200, map[string]any{"name": name, "sessions": sessions})
}

// POST /api/listeners/{name}/stop — 停止并返回最终快照。
func (s *Server) listenerStop(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.listeners == nil {
		writeErr(w, 503, "回连接收器未初始化")
		return
	}
	sessions, err := s.listeners.Stop(name)
	stopRelayTunnel(name) // ssh 中继隧道随监听器拆除（无隧道时为空操作）
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"stopped": name, "sessions": sessions})
}

// onListenerSession 处理回连接收器捕获的新会话（listener 包在首次读到数据时
// 异步回调）：写一条 fact 到任务探索图；会话内容像 shell 时自动登记 foothold
// 原语；最后唤醒 planner。这样异步回连（worker 已结束才连上）不会再被漏掉。
//
// 只对「像 shell」的会话落图并唤醒：监听器对公网开放，扫描器/OOB 回连可能成千
// 上万，每条都写 fact + Notify 会灌爆图谱和 planner。非 shell 会话仍可在
// listener_sessions 里看到，worker 需要时主动查。
func (s *Server) onListenerSession(taskID int64, name string, sess listener.Session) {
	if s == nil || s.m == nil || taskID <= 0 {
		return
	}
	if !looksLikeShell(sess.Preview) {
		return
	}
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok || t == nil || t.Store == nil {
		return
	}
	summary := fmt.Sprintf("回连接收器 %s 捕获新会话 %s", name, sess.Remote)
	detail := sess.Preview
	if len(detail) > 2000 {
		// 回退到 rune 边界，避免把多字节 UTF-8 字符切成半个（JSON 会出 U+FFFD）。
		cut := 2000
		for cut > 0 && !utf8.RuneStart(detail[cut]) {
			cut--
		}
		detail = detail[:cut]
	}
	payload := map[string]any{"summary": summary, "detail": detail, "confidence": "observed"}
	id, err := t.Store.AddNode(db.KindFact, payload, 6, "confirmed", "listener", nil)
	if err != nil {
		return
	}
	// shell 特征 → 自动登记 foothold 原语，让 planner 的跳板块直接看到立足点。
	pp := map[string]any{
		"ptype":          "foothold",
		"target":         sess.Remote,
		"summary":        "回连 shell: " + firstLineText(sess.Preview, 60),
		"detail":         detail,
		"source_node_id": id,
	}
	_, _ = t.Store.AddNode(db.KindPrimitive, pp, 8, db.StatePrimitiveAvailable, "listener", nil)
	t.trigMu.Lock()
	t.pendingTriggers = append(t.pendingTriggers, agent.TriggerEvent{Kind: "listener", Detail: summary})
	t.trigMu.Unlock()
	t.Notify()
}

// looksLikeShell 用强特征判断回连内容是否像交互式 shell（避免把 OOB/HTTP
// 回连误登记成 foothold）。
func looksLikeShell(preview string) bool {
	low := strings.ToLower(preview)
	for _, kw := range []string{"uid=", "gid=", "microsoft windows", "root@", "bash-", "sh-", "whoami"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}
