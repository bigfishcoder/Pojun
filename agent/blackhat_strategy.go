package agent

// 黑帽作战战略内核（v5）：把「高级黑帽指挥官的确定性部分」固化成纯 Go 计算。
//
// 为什么需要它：
//
//	Planner 每轮唤醒都是一个没有历史的新会话，靠模型在长上下文里"记得"算 ROI、
//	"记得"某个方向被 WAF 拦过、"记得"手里还攥着一份数据库口令——这在 30 轮以后
//	必然退化。这里把可确定的部分（分层定价、ROI 折算、失败归因、技术栈画像、
//	原语组合、超时阶梯）算成结构化结论，每轮置顶喂回模型；模型只负责它真正擅长
//	的部分：在多条已排序的攻击路径之间做战略取舍。
//
// 设计约束：
//   - 纯函数优先：不碰 DB、不碰网络、不读全局状态，全部可单测；
//   - 只给事实与菜单，不做取舍：攻击方向的最终选择权始终在 Planner；
//   - 输出面向提示词：每个结构都带紧凑渲染，直接进黑板 Index（字节预算敏感）。

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ── 资产定价分层（Tier）─────────────────────────────────────────────
//
// 高级黑帽的第一问不是「哪里还有洞」，而是「哪条路离核心控制权最近」。
// Tier 就是这个距离的粗粒度表达，参与优先级折算：同样的 ROI，打核心面
// 自动排在打外围营销站前面。
const (
	TierCrown = "crown" // 核心控制面：域控/IAM/K8s 控制面/核心库/资金后台/已控主机
	TierCore  = "core"  // 业务主干：API 网关/管理后台/CI-CD/代码库/内部微服务
	TierOuter = "outer" // 外围：静态站/营销页/未知指纹端口/边缘 CDN 资产
)

// NormalizeTier 归一资产分层写法；空值与未知值按 outer 处理（宁可低估，
// 避免模型随手写个 crown 就把外围资产的优先级抬到最高）。
func NormalizeTier(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case TierCrown, "核心", "crown_jewel", "critical":
		return TierCrown
	case TierCore, "主干", "business", "important":
		return TierCore
	case TierOuter, "外围", "edge", "low":
		return TierOuter
	}
	return TierOuter
}

// TierWeight 返回分层权重：核心面 1.0、主干 0.7、外围 0.4。
func TierWeight(tier string) float64 {
	switch NormalizeTier(tier) {
	case TierCrown:
		return 1.0
	case TierCore:
		return 0.7
	}
	return 0.4
}

// ── ROI 与优先级折算 ───────────────────────────────────────────────

// IntentROI 把四维因子折成 0–10 的 ROI：
//
//	ROI = (Impact*0.4 + Probability*0.3) / (1 + Cost*0.2 + Risk*0.1)
//
// Impact/Probability/Cost/Risk 取值域 0–10。分母恒 ≥1，避免零成本零风险把
// ROI 抬到无穷大（那会让"随便扫一下"永远排第一，正是要治的病）。
func IntentROI(impact, probability, cost, risk float64) float64 {
	num := clampFloat(impact, 0, 10)*0.4 + clampFloat(probability, 0, 10)*0.3
	den := 1 + clampFloat(cost, 0, 10)*0.2 + clampFloat(risk, 0, 10)*0.1
	return clampFloat(num/den, 0, 10)
}

// EffectivePriority 把 ROI 乘上分层权重后折成 1–10 的调度优先级。
func EffectivePriority(roi float64, tier string) int {
	p := int(math.Round(clampFloat(roi, 0, 10) * TierWeight(tier)))
	if p < 1 {
		p = 1
	}
	if p > 10 {
		p = 10
	}
	return p
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ── 能力原语（Primitive）───────────────────────────────────────────
//
// 原语是「已经攥在手里的下一跳能力」，不是漏洞本身。高级黑帽与脚本小子的
// 分水岭就在这里：前者把 InfoLeak/LFI/SSRF/凭据当积木攒成杀招，后者一个
// 一个报完就完事。
const (
	PrimCred         = "cred"          // 明文口令/Hash/私钥
	PrimToken        = "token"         // Cookie/JWT/API Key/云 AK-SK
	PrimSSRF         = "ssrf"          // 服务端请求伪造入口
	PrimLFI          = "lfi"           // 任意文件读/包含
	PrimUpload       = "upload"        // 可写文件落点
	PrimInfoLeak     = "infoleak"      // 路径/版本/报错/源码泄露
	PrimFoothold     = "foothold"      // WebShell/会话/命令执行立足点
	PrimInternalNet  = "internal_net"  // 内网网段/路由/可达主机清单
	PrimReverseSpec  = "reverse_spec"  // 逆向还原的接口路径/签名算法/密钥
	PrimOASTCallback = "oast_callback" // 已投递的回调证明（oast token）
	PrimStoredSink   = "stored_sink"   // 会被后台/异步消费的存储型入口
	PrimWAFBypass    = "waf_bypass"    // 已验证的绕过手法
)

var primitiveTypes = map[string]bool{
	PrimCred: true, PrimToken: true, PrimSSRF: true, PrimLFI: true,
	PrimUpload: true, PrimInfoLeak: true, PrimFoothold: true, PrimInternalNet: true,
	PrimReverseSpec: true, PrimOASTCallback: true, PrimStoredSink: true, PrimWAFBypass: true,
}

// NormalizePrimitiveType 归一原语类型；未登记的类型返回空串（由调用方拒收），
// 避免模型随手造一个 "maybe_rce" 就让它混进合成池。
func NormalizePrimitiveType(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	if primitiveTypes[t] {
		return t
	}
	return ""
}

// PrimitiveLabel 返回原语的中文短名（渲染用）。
func PrimitiveLabel(t string) string {
	switch t {
	case PrimCred:
		return "凭据"
	case PrimToken:
		return "令牌"
	case PrimSSRF:
		return "SSRF"
	case PrimLFI:
		return "文件读"
	case PrimUpload:
		return "上传落点"
	case PrimInfoLeak:
		return "信息泄露"
	case PrimFoothold:
		return "立足点"
	case PrimInternalNet:
		return "内网可达"
	case PrimReverseSpec:
		return "逆向规范"
	case PrimOASTCallback:
		return "回调证明"
	case PrimStoredSink:
		return "存储型入口"
	case PrimWAFBypass:
		return "绕过手法"
	}
	return t
}

// ── 法医级失败归因（Forensic Blocker）───────────────────────────────
//
// 主干原本只记 "blocked/exhausted + 一句 lesson"。模型下一轮看到的只是
// 「失败了」，于是最常见的错误行为是原样重派。把终态特征归到七类根因上，
// 每类配一张架构级绕过菜单，才能把失败变成下一跳指令。
const (
	BlockDNS    = "dns_fail"            // 解析失败/NXDOMAIN
	BlockTLSNet = "tls_net_reset"       // 超时/连接重置/TLS 握手失败
	BlockWAF    = "waf_block"           // WAF/网关拦截（403/406/418/挑战页）
	BlockRate   = "rate_limit"          // 429/频控/封禁
	BlockAuth   = "auth_reject"         // 401/403 且是应用层鉴权拒绝
	BlockInput  = "input_filtered"      // 400/422/参数被清洗
	BlockHoney  = "honey_or_soft_block" // 假 200/软 404/蜜罐诱饵
)

// BlockerEvidence 是归类所需的原始证据（全部来自 activity 与响应）。
type BlockerEvidence struct {
	Status  int
	Body    string
	ErrText string
	Headers map[string]string
}

// wafBodySignatures 是常见 WAF/网关的响应特征词。
var wafBodySignatures = []string{
	"cloudflare", "cf-ray", "aliyun", "safeline", "modsecurity", "imperva",
	"akamai", "wallarm", "yunsuo", "360wzb", "waf", "blocked by",
	"访问被拦截", "请求被拦截", "安全策略", "您的请求存在异常",
}

// authBodySignatures 是应用层鉴权拒绝的响应特征词。
var authBodySignatures = []string{
	"unauthorized", "forbidden", "not authenticated", "access denied",
	"未登录", "请登录", "登录已过期", "无权限", "没有权限", "token invalid",
	"invalid token", "jwt", "credential",
}

// ClassifyBlocker 依据网络错误、状态码与响应体特征给出根因分类与特征指纹。
// 顺序有意义：网络层错误优先于状态码（连不上时状态码是 0），
// WAF 特征优先于通用鉴权（403 + Cloudflare 头应判 WAF，而不是 auth）。
func ClassifyBlocker(ev BlockerEvidence) (class, signature string) {
	errText := strings.ToLower(ev.ErrText)
	body := strings.ToLower(ev.Body)

	switch {
	case strings.Contains(errText, "no such host"),
		strings.Contains(errText, "server misbehaving"),
		strings.Contains(errText, "name resolution"),
		strings.Contains(errText, "nxdomain"),
		strings.Contains(errText, "lookup "):
		return BlockDNS, firstMatch(errText, []string{"no such host", "nxdomain", "lookup", "server misbehaving"})
	case strings.Contains(errText, "timeout"),
		strings.Contains(errText, "timed out"),
		strings.Contains(errText, "connection reset"),
		strings.Contains(errText, "connection refused"),
		strings.Contains(errText, "eof"),
		strings.Contains(errText, "tls:"),
		strings.Contains(errText, "handshake"),
		strings.Contains(errText, "broken pipe"):
		return BlockTLSNet, firstMatch(errText, []string{"timeout", "connection reset", "connection refused", "eof", "tls", "handshake"})
	}

	switch ev.Status {
	case 429:
		return BlockRate, "429"
	case 401:
		return BlockAuth, "401"
	case 400, 422:
		return BlockInput, fmt.Sprintf("%d", ev.Status)
	}

	if ev.Status == 403 || ev.Status == 406 || ev.Status == 418 {
		if hit := firstMatch(body, wafBodySignatures); hit != "" {
			return BlockWAF, "403/" + hit
		}
		if h := headerValue(ev.Headers, "server"); strings.Contains(strings.ToLower(h), "cloudflare") {
			return BlockWAF, "403/cloudflare"
		}
		if hit := firstMatch(body, authBodySignatures); hit != "" {
			return BlockAuth, "403/" + hit
		}
		return BlockWAF, fmt.Sprintf("%d", ev.Status)
	}

	if ev.Status == 200 && wafBodySignature(body) {
		return BlockHoney, "soft_200/" + firstMatch(body, wafBodySignatures)
	}
	return "", ""
}

func wafBodySignature(body string) bool { return firstMatch(body, wafBodySignatures) != "" }

func firstMatch(text string, needles []string) string {
	for _, n := range needles {
		if n != "" && strings.Contains(text, n) {
			return n
		}
	}
	return ""
}

func headerValue(h map[string]string, key string) string {
	for k, v := range h {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// BypassMenu 返回该根因下的架构级绕过菜单。注意这里的建议刻意「重」：
// 不是改 URL 编码这种表面功夫，而是直接质疑防线本身（源站、走私、解析歧义）。
func BypassMenu(class string) []string {
	switch class {
	case BlockDNS:
		return []string{
			"查历史 DNS/MX/SPF/证书 SAN 找同名其它解析",
			"改用已知 IP 直连（带 Host 头）验证是否解析层问题",
			"内网域名需从已控主机（foothold）侧解析",
		}
	case BlockWAF:
		return []string{
			"查历史 DNS/MX/SPF/证书 SAN/SSRF 回连定位真实源站 IP，绕开 CDN/WAF 整层",
			"试 HTTP 解析歧义：分块传输/双 Content-Type/参数污染/换方法与大小写",
			"找同功能老版本接口、内部旁路域名或未接入 WAF 的兄弟资产",
			"若已有 waf_bypass 原语，优先复用已验证手法",
		}
	case BlockRate:
		return []string{
			"降并发 + 指数退避，把请求摊到时间窗内",
			"换出口（代理池/已控主机跳板）继续验证",
			"合并批量接口，用一次请求覆盖多个对象",
		}
	case BlockAuth:
		return []string{
			"从弹药池取凭据（cred/token 原语）走 auth_request 重放",
			"改测认证前接口面：注册/找回/回调/导出/健康检查",
			"测 JWT 弱密钥/算法混淆，或 IDOR 直接换对象 ID",
		}
	case BlockInput:
		return []string{
			"转语义化编码（JSON→表单→multipart）换解析器",
			"二次编码/Unicode 归一化绕过关键字过滤",
			"从前端 JS 反推真实参数结构与校验规则（reverse_spec）",
		}
	case BlockHoney:
		return []string{
			"先做基线比对：同一路径换随机参数看响应是否恒定（软 404 识别）",
			"停止对该资产盲扫，改用低频定向验证单点假设",
			"严禁下载/执行目标递回的任何脚本或二进制（防反制）",
		}
	case BlockTLSNet:
		return []string{
			"换出口链路或已控跳板重试，排除本地网络因素",
			"降并发、拉长超时，避开网关限速窗口",
			"探测非标端口与源站 IP，绕开前置代理",
		}
	}
	return nil
}

// ── 技术栈战役画像（Archetype）─────────────────────────────────────
//
// 面对 K8s 云原生和面对传统 Java 政企系统，开局第一小时该干什么完全不同。
// 老手看一眼指纹就切整套战法；这里把这条直觉固化成确定性的画像匹配。
const (
	ArchCloudNative = "cloud_native_k8s"
	ArchSPAAPI      = "modern_spa_api"
	ArchJavaLegacy  = "legacy_java_enterprise"
	ArchPHPCMS      = "php_cms_edge"
	ArchADIntranet  = "ad_intranet"
)

var archetypeTechs = map[string][]string{
	ArchCloudNative: {"kubernetes", "k8s", "docker", "istio", "envoy", "helm", "containerd", "openshift", "rancher"},
	ArchSPAAPI:      {"react", "vue", "angular", "next.js", "nuxt", "webpack", "vite", "graphql", "svelte"},
	ArchJavaLegacy:  {"spring", "shiro", "weblogic", "struts", "fastjson", "tomcat", "jboss", "druid", "mybatis", "log4j"},
	ArchPHPCMS:      {"php", "thinkphp", "laravel", "wordpress", "discuz", "phpcms", "dedecms", "yii"},
	ArchADIntranet:  {"active directory", "kerberos", "ldap", "smb", "exchange", "iis", "windows server"},
}

var archetypePorts = map[string][]int{
	ArchCloudNative: {6443, 10250, 10255, 2375, 2376, 30000, 32000},
	ArchJavaLegacy:  {7001, 7002, 8080, 8081, 8088, 9042},
	ArchADIntranet:  {88, 389, 445, 636, 3268, 3389, 5985},
}

// DetectArchetypes 依据技术栈、开放端口与 URL 特征判定目标画像（可多标签）。
// 返回顺序固定（与 archetypeOrder 一致），保证渲染确定性。
func DetectArchetypes(techs []string, ports []int, urls []string) []string {
	lowerTech := make([]string, 0, len(techs))
	for _, t := range techs {
		lowerTech = append(lowerTech, strings.ToLower(t))
	}
	joinedURL := strings.ToLower(strings.Join(urls, " "))
	portSet := map[int]bool{}
	for _, p := range ports {
		portSet[p] = true
	}
	var out []string
	for _, arch := range archetypeOrder {
		hit := false
		for _, kw := range archetypeTechs[arch] {
			for _, t := range lowerTech {
				if strings.Contains(t, kw) {
					hit = true
					break
				}
			}
			if hit {
				break
			}
		}
		if !hit {
			for _, p := range archetypePorts[arch] {
				if portSet[p] {
					hit = true
					break
				}
			}
		}
		if !hit && arch == ArchSPAAPI {
			hit = strings.Contains(joinedURL, "/api/") || strings.Contains(joinedURL, "/graphql")
		}
		if hit {
			out = append(out, arch)
		}
	}
	return out
}

var archetypeOrder = []string{ArchCloudNative, ArchJavaLegacy, ArchADIntranet, ArchSPAAPI, ArchPHPCMS}

// ArchetypeLabel 返回画像中文名。
func ArchetypeLabel(a string) string {
	switch a {
	case ArchCloudNative:
		return "云原生/K8s"
	case ArchSPAAPI:
		return "现代 SPA/API"
	case ArchJavaLegacy:
		return "传统 Java 企业栈"
	case ArchPHPCMS:
		return "PHP/CMS 边缘"
	case ArchADIntranet:
		return "AD 域内网"
	}
	return a
}

// ArchetypePlaybook 返回该画像下的高胜率开局打法（一行，直接进提示词）。
func ArchetypePlaybook(a string) string {
	switch a {
	case ArchCloudNative:
		return "优先元数据(169.254.169.254)/SA Token/Kubelet 10250/Docker 2375；容器内查挂载与逃逸特征，云存储桶与 IAM 临时凭据是主战果"
	case ArchJavaLegacy:
		return "先摸 Actuator/Druid/Swagger/Nacos 泄露与默认口令；有版本即查反序列化链(JNDI/Fastjson/Shiro)；后台进得去就直接内存马维持"
	case ArchADIntranet:
		return "立足即打域内：先 whoami/group/net 摸域结构，抓本机凭据(LSASS/SAM/浏览器)，再 Kerberoasting/NTLM Relay/Pass-the-Hash 向高权主机推进"
	case ArchSPAAPI:
		return "先 js_audit 拉 .map 与 chunk 还原路由，用 reverse_spec 反推签名与参数；主攻 IDOR/批量赋值/JWT 信任/OAuth 回调/并发竞态"
	case ArchPHPCMS:
		return "先指纹定版本查已知链；主攻文件包含/上传解析差异/模板注入；拿到写入点即落 WebShell 并登记台账"
	}
	return ""
}

// ── 超时阶梯（Escalation Clock）────────────────────────────────────
//
// 高级黑帽不是"坚持到底"，而是有明确的止损与换角度节点。四档阶梯：
// 10 分钟纠偏、20 分钟换本质不同角度、30 分钟拆链、45 分钟停车。
const (
	EscalateNudgeAfter  = 10 * time.Minute
	EscalateSwitchAfter = 20 * time.Minute
	EscalateSplitAfter  = 30 * time.Minute
	EscalateParkAfter   = 45 * time.Minute
)

// EscalationStage 返回某条在跑方向当前所处的阶梯与建议动作。
func EscalationStage(elapsed time.Duration) (stage, advice string) {
	switch {
	case elapsed >= EscalateParkAfter:
		return "park", "停车：写清缺什么前置条件（missing_prereq）转 parked，把并发让给别的链"
	case elapsed >= EscalateSplitAfter:
		return "split", "拆链：只资助当前这一跳的最小验证，其余分支拆成独立意图"
	case elapsed >= EscalateSwitchAfter:
		return "switch", "换角度：切本质不同的维度（黑盒↔JS/源码审计、换服务、换身份）"
	case elapsed >= EscalateNudgeAfter:
		return "nudge", "纠偏：重读失败归因，禁止原样重试已被拦的向量"
	}
	return "", ""
}

// ── 弹药特征扫描 ──────────────────────────────────────────────────
//
// facts 是自由文本，高价值弹药（口令、AK-SK、内网段、WebShell 地址）经常
// 埋在摘要里没人用。这里用确定性正则把它们标出来，提醒 Planner 建原语。
var ammoPatterns = []struct {
	Kind string
	Re   *regexp.Regexp
}{
	{PrimToken, regexp.MustCompile(`(?i)\b(AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|sk-[A-Za-z0-9]{20,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`)},
	{PrimCred, regexp.MustCompile(`(?i)(password|passwd|pwd|口令|密码)\s*[:=：]\s*\S{4,}`)},
	{PrimInternalNet, regexp.MustCompile(`\b(10\.\d{1,3}|172\.(1[6-9]|2\d|3[01])|192\.168)\.\d{1,3}\.\d{1,3}(/\d{1,2})?\b`)},
	{PrimFoothold, regexp.MustCompile(`(?i)(webshell|冰蝎|哥斯拉|behinder|godzilla|cmd\.php|shell\.(php|jsp|aspx))`)},
	{PrimLFI, regexp.MustCompile(`(?i)(\.\./\.\./|/etc/passwd|win\.ini|file=|path=|include=)`)},
	{PrimSSRF, regexp.MustCompile(`(?i)(169\.254\.169\.254|metadata\.google|100\.100\.100\.200|ssrf)`)},
}

// ScanAmmo 返回文本命中的弹药类型集合（去重、有序）。
func ScanAmmo(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range ammoPatterns {
		if seen[p.Kind] {
			continue
		}
		if p.Re.MatchString(text) {
			seen[p.Kind] = true
			out = append(out, p.Kind)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ── 证伪账本（Refuted Ledger）─────────────────────────────────────
//
// 跨 30+ 轮唤醒不失忆的关键：把「某资产某维度已被证伪」压成一行索引，
// 并在 add_intent 时硬校验——没有新证据或新绕过向量，不许换马甲重试。
type RefutedEntry struct {
	AssetID   int64
	Dimension string
	IntentID  int64
	Reason    string
}

// RefutedKey 是账本的判等键。
func RefutedKey(assetID int64, dimension string) string {
	return fmt.Sprintf("%d|%s", assetID, strings.ToLower(strings.TrimSpace(dimension)))
}

// NotAllowedHold 是每种原语对应的「能解锁什么」说明（合成引擎用）。
var primitiveUnlocks = map[string]string{
	PrimCred:         "凭据：可对同簇管理面/SSH/DB/VPN 做复用喷射",
	PrimToken:        "令牌：可重放会话、换身份测越权、或打云控制面",
	PrimSSRF:         "SSRF：可打云元数据、内网无认证组件、或反连定位源站",
	PrimLFI:          "文件读：可取配置/密钥/源码，直接转灰盒",
	PrimUpload:       "上传落点：可试解析差异落 WebShell",
	PrimInfoLeak:     "信息泄露：可拼出隐藏路由与管理面清单",
	PrimFoothold:     "立足点：可做地形摸排、凭据收割与内网穿透",
	PrimInternalNet:  "内网可达：可直接派横向与代理隧道意图",
	PrimReverseSpec:  "逆向规范：可用还原的签名/参数直打隐藏接口",
	PrimOASTCallback: "回调证明：可判定盲打是否被异步/后台消费",
	PrimStoredSink:   "存储型入口：可投毒后被后台/异步任务消费",
	PrimWAFBypass:    "已验证绕过：可复用到同防护的同族资产",
}

// PrimitiveUnlock 返回该原语解锁的能力描述。
func PrimitiveUnlock(t string) string { return primitiveUnlocks[t] }

// ── 原语组合矩阵（确定性）─────────────────────────────────────────
//
// 提示词里已有组合矩阵（SSRF×内网、凭据×同簇管理面…），但模型自觉时强、偷懒
// 时退化。这里把「A×B→链」固化成确定性表：手里同时有 A 和 B 时直接给出可执行
// 链建议，置顶到 war 链块——两个 Low 拼成一条 High，比再扫十个目录值钱。
type chainCombo struct {
	A, B   string
	Chain  string
	Weight int // 预期收益权重：越高越优先（直接控制权 > 数据面 > 信息面）
}

var chainCombos = []chainCombo{
	{PrimCred, PrimInternalNet, "凭据×内网 → 横向喷射（先低权后高权，逐跳推进）", 10},
	{PrimFoothold, PrimCred, "立足点×凭据 → 凭据收割后横向", 9},
	{PrimSSRF, PrimToken, "SSRF×令牌 → 云元数据取 AK/SK 接管控制面", 9},
	{PrimLFI, PrimUpload, "文件读×上传点 → 读配置拿密钥 / 写配置转 RCE", 8},
	{PrimUpload, PrimFoothold, "上传落点×立足点 → 落 WebShell 巩固", 8},
	{PrimFoothold, PrimInternalNet, "立足点×内网可达 → 代理隧道进内网", 7},
	{PrimSSRF, PrimInternalNet, "SSRF×内网 → 打内网未授权组件", 7},
	{PrimLFI, PrimCred, "文件读×凭据 → 读配置拿口令后复用", 6},
	{PrimStoredSink, PrimOASTCallback, "存储入口×回调 → 二阶盲打收割", 6},
	{PrimInfoLeak, PrimReverseSpec, "泄露×逆向规范 → 隐藏接口直打", 5},
}

// SynthesizeCombos 返回手里原语能组成的确定性链（去重、按预期收益降序）。
func SynthesizeCombos(have map[string]bool) []string {
	if len(have) == 0 {
		return nil
	}
	type hit struct {
		chain  string
		weight int
	}
	var hits []hit
	seen := map[string]bool{}
	for _, c := range chainCombos {
		if !have[c.A] || !have[c.B] {
			continue
		}
		if seen[c.Chain] {
			continue
		}
		seen[c.Chain] = true
		hits = append(hits, hit{c.Chain, c.Weight})
	}
	// 按权重降序：直接控制权（凭据×内网）排在信息面（泄露×逆向）前面。
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].weight > hits[j].weight })
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.chain
	}
	return out
}
