package server

// 咨询上下文脱敏（v6.5）：consult 会把 planner 的真实上下文发给**另一个厂商**
// 的模型，域名/IP/凭据直接发出去等于把目标情报泄露给第三方。这里做一层保守
// 脱敏——只替换「标识」，保留全部技术语义（路径、状态码、响应头、报错原文、
// 技术栈），因此不影响咨询质量；模型回复里的占位符在返回 planner 前还原，
// planner 侧完全无感知。

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// consultCredRE 匹配 key=value 形态的凭据，保留键名与分隔符，只替换值。
var consultCredRE = regexp.MustCompile(`(?i)\b(password|passwd|pwd|token|secret|api[_-]?key|apikey|authorization|cookie|session(?:id)?|jwt|access[_-]?key|private[_-]?key)\b(\s*[:=]\s*)(["']?)([A-Za-z0-9_\-\.=+/]{8,})(["']?)`)

// consultBearerRE 匹配 Authorization: Bearer <token> 这类无分隔符的凭据。
var consultBearerRE = regexp.MustCompile(`(?i)\b(bearer)\s+([A-Za-z0-9_\-\.=+/]{16,})`)

var consultEmailRE = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)

var consultIPv4RE = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?\b`)

// consultHostRE 匹配域名形态；文件扩展名在 mapHost 里排除，避免把
// output-1796816105-1.txt 当成主机。
var consultHostRE = regexp.MustCompile(`\b(?:[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,24}\b`)

// consultFileExt 是常见文件扩展名，命中则不当作域名脱敏。
var consultFileExt = map[string]bool{
	"txt": true, "json": true, "jsonl": true, "log": true, "md": true, "html": true,
	"htm": true, "php": true, "js": true, "css": true, "map": true, "png": true,
	"jpg": true, "jpeg": true, "gif": true, "svg": true, "webp": true, "ico": true,
	"zip": true, "gz": true, "tar": true, "rar": true, "7z": true, "xml": true,
	"yaml": true, "yml": true, "conf": true, "ini": true, "db": true, "sql": true,
	"csv": true, "pdf": true, "doc": true, "docx": true, "xls": true, "xlsx": true,
	"go": true, "py": true, "sh": true, "rb": true, "java": true, "so": true,
	"dll": true, "exe": true, "bin": true, "apk": true, "jar": true, "war": true,
	"bak": true, "tmp": true, "out": true, "err": true, "pem": true, "crt": true,
	"key": true, "p12": true, "env": true, "lock": true, "sum": true, "mod": true,
}

// consultTLD 是允许脱敏的顶级域白名单。只按「两段以上 + 末段在名单里」判断，
// 避免把 JSON 字段名（payload.user.name / data.type）当成域名替换掉。
// name / id / type 等虽可能是真实 TLD，但作为字段后缀更常见，故意不收。
var consultTLD = map[string]bool{
	"com": true, "net": true, "org": true, "cn": true, "io": true, "top": true,
	"xyz": true, "app": true, "dev": true, "me": true, "co": true, "info": true,
	"biz": true, "cc": true, "tv": true, "site": true, "online": true, "shop": true,
	"club": true, "vip": true, "pro": true, "link": true, "live": true, "fun": true,
	"space": true, "website": true, "tech": true, "store": true, "blog": true,
	"wiki": true, "cloud": true, "host": true, "agency": true, "solutions": true,
	"systems": true, "ai": true, "us": true, "uk": true, "jp": true, "hk": true,
	"tw": true, "sg": true, "de": true, "fr": true, "ru": true, "br": true,
	"in": true, "au": true, "ca": true, "ch": true, "nl": true, "se": true,
	"no": true, "fi": true, "dk": true, "pl": true, "it": true, "es": true,
	"pt": true, "kr": true, "id": true, "my": true, "th": true, "vn": true,
	"ph": true, "tr": true, "il": true, "ae": true, "sa": true, "za": true,
	"mx": true, "ar": true, "cl": true, "pe": true, "nz": true, "ie": true,
	"be": true, "at": true, "cz": true, "gr": true, "hu": true, "ro": true,
	"sk": true, "si": true, "bg": true, "hr": true, "ee": true, "lv": true,
	"lt": true, "lu": true, "mt": true, "cy": true, "is": true, "eu": true,
	"asia": true, "mobi": true, "travel": true, "jobs": true, "cat": true,
	"coop": true, "aero": true, "museum": true, "post": true, "int": true,
	"gov": true, "edu": true, "mil": true,
}

// consultRedactor 在一次咨询内保持映射稳定：同一个真实标识始终映射到同一个
// 占位符，模型才能看出「A 和 A 是同一个」。
type consultRedactor struct {
	domains map[string]string // 真实 → 占位符
	ips     map[string]string
	seqIP   int
	seqHost int
}

func newConsultRedactor() *consultRedactor {
	return &consultRedactor{domains: map[string]string{}, ips: map[string]string{}}
}

// redact 返回脱敏后的文本。顺序：凭据 → 邮箱 → IP → 主机名。
func (r *consultRedactor) redact(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	s = consultCredRE.ReplaceAllString(s, "$1$2$3<redacted>$5")
	s = consultBearerRE.ReplaceAllString(s, "$1 <redacted>")
	s = consultEmailRE.ReplaceAllString(s, "<email>")
	s = consultIPv4RE.ReplaceAllStringFunc(s, r.mapIP)
	s = consultHostRE.ReplaceAllStringFunc(s, r.mapHost)
	return s
}

func (r *consultRedactor) mapIP(ip string) string {
	if v, ok := r.ips[ip]; ok {
		return v
	}
	r.seqIP++
	v := fmt.Sprintf("<ip-%d>", r.seqIP)
	r.ips[ip] = v
	return v
}

func (r *consultRedactor) mapHost(h string) string {
	lower := strings.ToLower(h)
	parts := strings.Split(lower, ".")
	if len(parts) < 2 {
		return h
	}
	// 文件扩展名不脱敏（output.txt / results.json / a.b.php）。
	if consultFileExt[parts[len(parts)-1]] {
		return h
	}
	// 末段不在 TLD 白名单里，按字段名/文件名处理，不脱敏。
	if !consultTLD[parts[len(parts)-1]] {
		return h
	}
	if v, ok := r.domains[lower]; ok {
		return v
	}
	// 注册域（最后两段）单独编号；子域前缀保留，模型仍能看出 api/app 同属一个域。
	base := strings.Join(parts[len(parts)-2:], ".")
	vb, ok := r.domains[base]
	if !ok {
		r.seqHost++
		vb = fmt.Sprintf("<domain-%d>", r.seqHost)
		r.domains[base] = vb
	}
	if len(parts) > 2 {
		v := strings.Join(parts[:len(parts)-2], ".") + "." + vb
		r.domains[lower] = v
		return v
	}
	r.domains[lower] = vb
	return vb
}

// restore 把模型回复里的占位符还原成真实标识，planner 侧无感知。
// 按占位符长度降序替换，避免 <domain-1> 与 <domain-11> 前缀互相污染。
func (r *consultRedactor) restore(s string) string {
	type pair struct{ placeholder, real string }
	var items []pair
	for real, ph := range r.domains {
		items = append(items, pair{ph, real})
	}
	for real, ph := range r.ips {
		items = append(items, pair{ph, real})
	}
	sort.Slice(items, func(i, j int) bool { return len(items[i].placeholder) > len(items[j].placeholder) })
	for _, it := range items {
		s = strings.ReplaceAll(s, it.placeholder, it.real)
	}
	return s
}
