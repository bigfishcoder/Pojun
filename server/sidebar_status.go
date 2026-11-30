package server

import "net/http"

// 侧栏实时态势（S2 下放自内部版 908b1eee/d474c53d，按公开版能力裁剪）：
// 任务运行数 / 可用出口数。页面轮询低频（15s），因此这里只做廉价 COUNT，
// 不触目标、不读大表。c2_online 依赖原生 C2（公开版未含），不下发。
func (s *Server) sidebarStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"tasks_running": 0, "proxy_usable": 0}
	if s.m != nil && s.m.pg != nil {
		var n int
		if err := s.m.pg.QueryRow(`SELECT count(*) FROM tasks
WHERE deleted_at IS NULL AND completed_at IS NULL AND paused=false`).Scan(&n); err == nil {
			out["tasks_running"] = n
		}
	}
	if s.m != nil && s.m.traffic != nil {
		out["proxy_usable"] = s.usableProxyCount(s.m.traffic.ProxyPoolStatus())
	}
	writeJSON(w, http.StatusOK, out)
}
