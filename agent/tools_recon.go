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

// originUnmask 是源站回溯判定器：把 CDN 识别材料 + 候选来源变成结构化结论。
func (t *ToolSet) originUnmask() actool.CoreTool {
	return readTool("origin_unmask",
		"源站回溯判定器：目标前置了 CDN/WAF 时，把「该打哪个 IP」算出来。"+
			"输入是已经收集到的材料（当前解析 IP、响应头/证书文本、子域解析映射、证书 SAN、历史 DNS），"+
			"输出 CDN 判定 + 源站候选表（带证据强度）+ 下一步验证命令（含 curl --resolve / Host 头伪造）。"+
			"先用 dns/证书/子域枚举工具（或 Bash 跑 dig/curl）拿到原文，再把这个工具当判定器用——它不发请求。"+
			"判据：解析落在公开 CDN 段=源站未暴露；子域直连非 CDN IP=经典源站泄露；证书 SAN=同基础设施扩展。",
		obj(map[string]any{
			"host":         str("目标主域（与 Host 头一致）"),
			"resolved_ips": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "当前 A 记录解析到的 IPv4 列表"},
			"header_blob":  str("目标响应的全部响应头 + 证书 Subject/Issuer/CN 拼接文本（用于 CDN/WAF 指纹识别）"),
			"sub_domain_ips": map[string]any{
				"type":                 "object",
				"description":          "子域名 → 解析 IP 列表，如 {\"mail.example.com\":[\"1.2.3.4\"]}",
				"additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"cert_sans":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "同证书 SAN 里的域名"},
			"history_ips": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "历史 DNS 解析过的 IP（迁移前可能是源站）"},
		}, "host"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Host        string              `json:"host"`
				ResolvedIPs []string            `json:"resolved_ips"`
				HeaderBlob  string              `json:"header_blob"`
				SubDomainIP map[string][]string `json:"sub_domain_ips"`
				CertSANs    []string            `json:"cert_sans"`
				HistoryIPs  []string            `json:"history_ips"`
			}
			_ = json.Unmarshal(in, &a)
			host := strings.TrimSpace(a.Host)
			if host == "" {
				return actool.Errorf("host 不能为空"), nil
			}
			rep := recon.AnalyzeOrigin(host, a.ResolvedIPs, a.HeaderBlob, a.SubDomainIP, a.CertSANs, a.HistoryIPs)
			return jsonResult(rep)
		})
}

// privEscalationPlan 是提权与横向判定器：把落地后的环境探测输出变成可执行路径清单。
func (t *ToolSet) privEscalationPlan() actool.CoreTool {
	return readTool("priv_escalation_plan",
		"提权与横向判定器：拿到 webshell/低权后，把环境探测输出算成按优先级排序的提权路径 + 横向线索。"+
			"各字段可选，一次可传多段——传多少算多少："+
			"id_output（id/whoami）、uname_output（uname -a）、os_release、sudo_list（sudo -l）、"+
			"suid（find / -perm -4000 2>/dev/null）、caps（getcap -r / 2>/dev/null）、cron、"+
			"mounts（cat /proc/mounts）、docker_sock（ls -la /var/run/docker.sock）、env_output、"+
			"ssh_keys（~/.ssh 内容）、history_files、config_files（web 配置/.env/db 配置）。"+
			"先用 webshell_exec / bash 跑这些命令拿原文，再交给本工具判定——它不执行命令。"+
			"输出：容器判定、root 判定、提权路径（docker.sock/lxd/sudo/SUID/capabilities/cron/内核，按可靠度排序，每条带可直接跑的命令）、"+
			"横向线索（SSH 私钥/配置里的凭据/历史命令里的内网目标）、共享托管等环境的专用提示。",
		obj(map[string]any{
			"id_output":     str("id / whoami 输出"),
			"uname_output":  str("uname -a 输出"),
			"os_release":    str("cat /etc/os-release 输出"),
			"sudo_list":     str("sudo -l 输出"),
			"suid":          str("find / -perm -4000 2>/dev/null 输出"),
			"caps":          str("getcap -r / 2>/dev/null 输出"),
			"cron":          str("cat /etc/crontab 与 ls -la /etc/cron* 输出"),
			"writable_dirs": str("find / -writable -type d 2>/dev/null 节选"),
			"mounts":        str("mount 或 cat /proc/mounts 输出"),
			"docker_sock":   str("ls -la /var/run/docker.sock 或 docker ps 输出"),
			"env_output":    str("env 输出"),
			"passwd_file":   str("cat /etc/passwd 输出"),
			"ssh_keys":      str("ls -la ~/.ssh 与私钥内容节选"),
			"history_files": str("cat ~/.bash_history 等历史命令"),
			"config_files":  str("web 配置/.env/数据库配置内容"),
			"shadow_read":   str("cat /etc/shadow 是否成功的输出"),
			"target_kind":   str("环境类型：shared_hosting / docker / vm / bastion / unknown（默认 unknown）"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a recon.PrivInput
			_ = json.Unmarshal(in, &a)
			rep := recon.AnalyzePrivilege(a)
			return jsonResult(rep)
		})
}

// ReconTools 返回立足点侦察解析工具集。
func (t *ToolSet) ReconTools() []actool.CoreTool {
	return []actool.CoreTool{t.pivotRecon(), t.originUnmask(), t.privEscalationPlan()}
}
