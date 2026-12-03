package agent

// 立足点被动侦察解析工具：把 ip addr / route / arp / hosts / netstat 的命令
// 输出解析成结构化拓扑，并给出高价值推断。
//
// 为什么单独做一个解析工具而不是让模型读原始输出：这些命令的输出格式在
// Linux/Windows、busybox/iproute2、中文/英文 locale 下差异很大，模型直接读
// 容易漏（尤其是静态路由和 established 对端）。解析层用固定规则提取，
// 模型只需要判断哪些段值得打。
//
// 边界：纯函数，不执行命令、不碰数据库、不发网络请求。执行仍由 bash/http 工具负责。

import (
	"context"
	"encoding/json"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/chu0119/pojun/recon"
)

// pivotRecon 一次解析多段命令输出。
func (t *ToolSet) pivotRecon() actool.CoreTool {
	return readTool("pivot_recon",
		"解析立足点被动侦察的命令输出，输出结构化拓扑 + 高价值推断。"+
			"各字段可选，一次可传多段：nics（ip addr / ifconfig / ipconfig /all）、routes（ip route / route -n / route print）、"+
			"neighbors（arp -a / ip neigh）、hosts（cat /etc/hosts 或 Windows hosts）、conn（netstat -an / ss -an / netstat -ano）。"+
			"先用 bash/webshell_exec 跑命令拿到原文，再把这个工具当解析器用。"+
			"推断口径：多网卡=潜在跳板；非默认静态路由=管理员显式配过、必通且通常有业务价值；"+
			"established 对端=已证明可通的主机；ARP 邻居=同段活跃主机。",
		obj(map[string]any{
			"nics_output":      str("ip addr / ifconfig / ipconfig /all 的原文"),
			"routes_output":    str("ip route / route -n / route print 的原文"),
			"neighbors_output": str("arp -a / ip neigh 的原文"),
			"hosts_output":     str("cat /etc/hosts 或 Windows hosts 文件原文"),
			"conn_output":      str("netstat -an / ss -an / netstat -ano 的原文"),
			"target_os":        str("目标系统 linux（默认）/ windows，影响解析分支"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				NICs      string `json:"nics_output"`
				Routes    string `json:"routes_output"`
				Neighbors string `json:"neighbors_output"`
				Hosts     string `json:"hosts_output"`
				Conn      string `json:"conn_output"`
				OS        string `json:"target_os"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.NICs+a.Routes+a.Neighbors+a.Hosts+a.Conn) == "" {
				return actool.Errorf("至少给一段输出（nics_output / routes_output / neighbors_output / hosts_output / conn_output）"), nil
			}
			var rep recon.ReconReport
			if a.NICs != "" {
				rep.NICs = recon.ParseNICsAuto(a.NICs)
			}
			if a.Routes != "" {
				rep.Routes = recon.ParseRoutesAuto(a.Routes)
			}
			if a.Neighbors != "" {
				rep.Neighbors = recon.ParseNeighbors(a.Neighbors)
			}
			if a.Hosts != "" {
				rep.HostsEntries = recon.ParseHosts(a.Hosts)
			}
			if a.Conn != "" {
				rep.Listening, rep.Peers = recon.ParseConnTable(a.Conn)
			}
			inf := recon.Infer(&rep)
			// 监听端口带常见服务名，省掉模型再查一次。
			type lsn struct {
				Port    int    `json:"port"`
				Proto   string `json:"proto"`
				Service string `json:"service,omitempty"`
			}
			ls := make([]lsn, 0, len(rep.Listening))
			for _, l := range rep.Listening {
				ls = append(ls, lsn{Port: l.Port, Proto: l.Proto, Service: recon.ServiceOf(l.Port)})
			}
			return jsonResult(map[string]any{
				"nics":          rep.NICs,
				"routes":        rep.Routes,
				"neighbors":     rep.Neighbors,
				"hosts_entries": rep.HostsEntries,
				"listening":     ls,
				"peers":         rep.Peers,
				"inferences":    inf,
				"note":          "inferences 是判据提示不是结论；下一步优先打 proven_peer 与 static_route 指向的段。",
			})
		})
}

// ReconTools 返回立足点侦察解析工具集。
func (t *ToolSet) ReconTools() []actool.CoreTool {
	return []actool.CoreTool{t.pivotRecon()}
}
