package recon

// 源站回溯（origin unmask）的判定层：把「CDN/WAF 识别 + 候选源站证据」变成
// 结构化结论。与 recon.go 同一条设计原则——纯函数，不碰 DB、不发请求、
// 不执行命令；执行面（DNS 历史查询、Censys/Shodan 检索、证书查询）由
// agent 层工具负责拼装与下发。
//
// 判据骨架（照站群渗透实战里 CDN 绕过的固定套路）：
//   - 当前解析 IP 落在已知 CDN/WAF 段 → 判定前置了 CDN，必须回溯源站；
//   - 非 CDN 解析 = 直接暴露的源站候选（最高价值，无需回溯）；
//   - 子域里未上 CDN 的直连 IP = 经典源站泄露点（邮件、ftp、oa、旧后台）；
//   - 证书 SAN 里出现的新域名/IP = 同基础设施扩展；
//   - 历史 DNS 记录里有非 CDN 段 IP = 迁移前的真实源站。

import (
	"net/netip"
	"sort"
	"strings"
)

// CDN 厂商的典型特征字段（用于被动识别：响应头 / 证书签发者 / 解析段）。
var cdnSignatures = map[string][]string{
	"cloudflare": {"cloudflare", "cf-ray", "__cfduid", "cf-cache-status"},
	"akamai":     {"akamai", "akamaighost", "edgesuite", "edgekey"},
	"fastly":     {"fastly", "x-fastly", "x-served-by"},
	"cloudfront": {"cloudfront", "x-amz-cf-id", "x-amz-cf-pop"},
	"aliyun":     {"aliyun", "alicdn", "kunlun", "x-oss-", "via: cache"},
	"tencent":    {"tencent", "qcloud", "cdntip", "x-nws-"},
	"wangsu":     {"wangsu", "wscdn", "x-ws-request-id"},
	"baidu":      {"baidu", "yunjiasu", "bce-cdn"},
	"azure":      {"azure", "azurefd", "x-azure-ref"},
	"gcore":      {"gcore", "gcdn"},
	"sucuri":     {"sucuri", "x-sucuri-id"},
	"imperva":    {"imperva", "incapsula", "x-iinfo"},
	"stackpath":  {"stackpath", "netdna"},
	"bunny":      {"bunnycdn", "bunny.net"},
	"jsdelivr":   {"jsdelivr"},
	"vercel":     {"vercel", "x-vercel-id"},
	"netlify":    {"netlify", "x-nf-request-id"},
	"google":     {"google frontend", "gws", "x-goog-"},
	"aws-s3":     {"amazons3", "x-amz-request-id"},
}

// cdnCIDRs 是公开的 CDN/WAF 出口段（精选，覆盖灰产最常套的几家）。
// 判定口径：目标解析 IP 落在这些段内 → 前置了 CDN，源站还没摸到。
var cdnCIDRs = []string{
	// Cloudflare
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22",
	"141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20",
	"197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13",
	"104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	// Fastly
	"151.101.0.0/16", "199.232.0.0/16", "23.235.32.0/20", "43.249.72.0/22",
	// Akamai
	"23.32.0.0/11", "23.64.0.0/14", "96.16.0.0/15", "184.24.0.0/13",
	// AWS CloudFront（节选）
	"13.32.0.0/15", "13.224.0.0/14", "52.84.0.0/15", "54.230.0.0/16",
	"99.84.0.0/16", "143.204.0.0/16", "204.246.164.0/22",
	// 阿里云 CDN
	"47.246.0.0/16", "59.82.0.0/16", "103.107.216.0/22", "116.62.0.0/16",
	// 腾讯云 CDN
	"119.28.0.0/16", "129.28.0.0/16", "150.109.0.0/16",
	// 网宿
	"42.236.0.0/16", "61.164.128.0/18", "117.169.0.0/16",
	// Imperva / Incapsula
	"45.64.64.0/22", "107.154.0.0/16", "199.83.128.0/21",
	// Sucuri
	"192.124.249.0/24", "185.93.2.0/24",
	// Google
	"34.96.0.0/14", "35.190.0.0/17", "142.250.0.0/15",
	// Azure Front Door
	"13.107.0.0/16", "20.190.128.0/18", "40.126.0.0/18",
}

var cdnPrefixes = func() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cdnCIDRs))
	for _, s := range cdnCIDRs {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}()

// behindCDNRange 判断当前解析 IP 是否落在公开 CDN 段内（源站未暴露）。
func (o *OriginReport) behindCDNRange() bool {
	for _, ip := range o.ResolvedIPs {
		addr, err := netip.ParseAddr(ip)
		if err != nil || !addr.Is4() {
			continue
		}
		for _, p := range cdnPrefixes {
			if p.Contains(addr) {
				return true
			}
		}
	}
	return false
}

// OriginCandidate 是一条源站候选，带证据强度。
type OriginCandidate struct {
	IP       string `json:"ip"`
	Evidence string `json:"evidence"`  // 候选来源：direct_sub | cert_san | history_dns | sibling_no_cdn
	Strength string `json:"strength"`  // strong | medium | weak
	SourceOf string `json:"source_of"` // 具体来源（子域名、证书 CN、历史记录时间点）
	Note     string `json:"note,omitempty"`
}

// OriginReport 是一次源站回溯的结构化结论。
type OriginReport struct {
	Host        string            `json:"host"`
	ResolvedIPs []string          `json:"resolved_ips"`
	CDNVendor   string            `json:"cdn_vendor"` // 命中的 CDN 厂商，空 = 未识别
	BehindCDN   bool              `json:"behind_cdn"`
	CDNEvidence []string          `json:"cdn_evidence"` // 判定依据逐条
	Candidates  []OriginCandidate `json:"candidates"`
	WAFHints    []string          `json:"waf_hints"`
	Blocked     bool              `json:"blocked"` // 直连源站会被 Host 校验/WAF 拦
	NextSteps   []string          `json:"next_steps"`
}

// cdnVendorFromSignature 从响应头/证书签发者文本里识别 CDN 厂商。
func cdnVendorFromSignature(blob string) string {
	low := strings.ToLower(blob)
	// 按签名长度降序，先匹配特征更长的，避免 "google" 被 "googleapis" 之类干扰。
	keys := make([]string, 0, len(cdnSignatures))
	for k := range cdnSignatures {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, vendor := range keys {
		for _, sig := range cdnSignatures[vendor] {
			if strings.Contains(low, sig) {
				return vendor
			}
		}
	}
	return ""
}

// AnalyzeOrigin 把收集到的原材料变成源站回溯结论。
//
// resolvedIPs  当前 DNS 解析到的 IP（A/AAAA 的 v4 部分）
// headerBlob   目标响应的全部头 + 证书签发者/CN 拼接文本（用于 CDN 识别）
// subs         已枚举的子域 → 解析 IP 映射
// certSANs     同证书 SAN 里出现的域名
// historyIPs   历史 DNS 解析到的 IP（迁移前可能仍是源站）
func AnalyzeOrigin(host string, resolvedIPs []string, headerBlob string, subs map[string][]string, certSANs []string, historyIPs []string) OriginReport {
	rep := OriginReport{Host: host, ResolvedIPs: dedupStrings(resolvedIPs)}

	vendor := cdnVendorFromSignature(headerBlob)
	if vendor != "" {
		rep.CDNVendor = vendor
		rep.BehindCDN = true
		rep.CDNEvidence = append(rep.CDNEvidence, "响应头/证书命中 "+vendor+" 特征")
	}
	if rep.behindCDNRange() {
		rep.BehindCDN = true
		rep.CDNEvidence = append(rep.CDNEvidence,
			"当前解析 IP 落在公开 CDN 段内（源站 IP 未暴露）")
	}

	// 非 CDN 解析 = 直接暴露的源站候选，证据最强。
	if !rep.behindCDNRange() && len(rep.ResolvedIPs) > 0 {
		for _, ip := range rep.ResolvedIPs {
			rep.Candidates = append(rep.Candidates, OriginCandidate{
				IP: ip, Evidence: "direct_resolve", Strength: "strong",
				SourceOf: host,
				Note:     "主域直接解析到非 CDN 段，本身就是源站（先验证 22/3306/6379 等管理端口是否直连开放）",
			})
		}
	}

	// 子域里没上 CDN 的 IP —— 源站泄露的经典来源。
	for sub, ips := range subs {
		for _, ip := range ips {
			if ipIsCDN(ip) {
				continue
			}
			rep.Candidates = append(rep.Candidates, OriginCandidate{
				IP: ip, Evidence: "direct_sub", Strength: "strong",
				SourceOf: sub,
				Note:     "子域未上 CDN，直连 IP 往往与主站同源（同机房/同源站机）",
			})
		}
	}

	// 证书 SAN：同证书覆盖的域名通常同源站。
	for _, san := range dedupStrings(certSANs) {
		if strings.EqualFold(san, host) {
			continue
		}
		rep.Candidates = append(rep.Candidates,
			OriginCandidate{IP: "", Evidence: "cert_san", Strength: "medium",
				SourceOf: san,
				Note:     "同证书内的域名，解析后大概率指向同一源站；用 dns 工具解析它再与本表比对"})
	}

	// 历史 DNS：迁移到 CDN 之前的 IP 可能还在跑旧源站。
	for _, ip := range dedupStrings(historyIPs) {
		if ipIsCDN(ip) {
			continue
		}
		rep.Candidates = append(rep.Candidates, OriginCandidate{
			IP: ip, Evidence: "history_dns", Strength: "medium",
			SourceOf: "历史 DNS",
			Note:     "迁移到 CDN 前的解析 IP；验证：直连时带原始 Host 头，看是否回同一页面",
		})
	}

	// WAF 提示：命中常见 WAF 指纹时，直连源站可能被 Host 校验拦。
	if waf := wafVendorFromSignature(headerBlob); waf != "" {
		rep.WAFHints = append(rep.WAFHints, waf)
		rep.Blocked = true
	}

	rep.NextSteps = originNextSteps(rep)
	return rep
}

func ipIsCDN(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() {
		return false
	}
	for _, p := range cdnPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

var wafSignatures = map[string][]string{
	"cloudflare":  {"cloudflare", "cf-ray"},
	"modsecurity": {"mod_security", "modsecurity", "not acceptable"},
	"safeline":    {"safeline", "chaitin", "x-safe-line"},
	"aliyun-waf":  {"aliyun", "yundun", "aliyundun"},
	"tencent-waf": {"tencent", "tsec", "stgw"},
	"imperva":     {"incapsula", "imperva", "x-iinfo"},
	"f5-bigip":    {"bigipserver", "f5", "x-wa-info"},
	"akamai":      {"akamai", "ak_bmsc"},
}

func wafVendorFromSignature(blob string) string {
	low := strings.ToLower(blob)
	for vendor, sigs := range wafSignatures {
		for _, s := range sigs {
			if strings.Contains(low, s) {
				return vendor
			}
		}
	}
	return ""
}

func originNextSteps(rep OriginReport) []string {
	steps := []string{}
	if !rep.BehindCDN {
		steps = append(steps,
			"未识别到 CDN：解析 IP 即源站。直接对 "+strings.Join(rep.ResolvedIPs, ",")+" 做全端口扫描（nmap -Pn -p- --min-rate 2000）",
			"源站暴露时优先查非标端口上的管理面：宝塔 8888、phpMyAdmin 888、Redis 6379、MySQL 3306、SSH 22")
		if rep.Blocked {
			steps = append(steps, "检测到 WAF 指纹：直连源站时用 curl --resolve 带原 Host 头，逐端口验证回显是否同一页面")
		}
		return steps
	}
	steps = append(steps,
		"已确认前置 CDN：当前 IP 不可作为攻击面。按候选表逐条验证",
		"每个候选 IP 用 curl -sSI -H 'Host: "+rep.Host+"' http://<ip>/ ，回显与 CDN 一致即命中源站",
		"源站确认后：先扫全端口（源站往往管理端口直开），再比对其指纹与主站是否一致")
	if rep.Blocked {
		steps = append(steps,
			"WAF 在源站前：Host 头校验失败会 403。试 X-Forwarded-For 伪造内网 IP（127.0.0.1 / 内网段）看是否绕过白名单校验")
	}
	return steps
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
