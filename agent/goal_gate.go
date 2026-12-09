package agent

import (
	"encoding/json"
	"strings"

	"github.com/chu0119/pojun/db"
)

// capabilityGoalTerms 是「目标要求拿到实际能力/高危结果」的关键词。命中这些
// 词的目标不能用「未发现入口」这类否定性事实或 low/medium 信息发现来证明，
// 否则 planner 可以借 prove_goal 把所有目标标 met，绕过 goal_met 的收官闸门，
// 让任务以 done 结束而实际没有拿到要求的能力。
//
// 只列结果性词，不列「管理员」这种会出现在侦察目标里的宽泛词。
var capabilityGoalTerms = []string{
	"rce", "远程代码执行", "命令执行", "代码执行",
	"getshell", "webshell", "反弹shell", "反弹 shell", "reverse shell",
	"控制权", "管理员权限", "管理员控制权", "管理员凭据", "domain admin",
	"root权限", "root 权限", "提权", "privilege escalation",
	"立足点", "foothold", "敏感数据", "数据泄露", "高危数据", "越权访问", "越权泄露", "敏感信息泄露",
}

// capabilityGoalNegativePhrases 表示目标是「确认是否存在/排查」，不是「拿到」。
// 这类目标用否定性 fact 证明是合法的，不能套用能力型门槛。
var capabilityGoalNegativePhrases = []string{
	"是否存在", "是否可", "确认是否", "排查", "探测", "评估是否存在",
	"有无", "whether", "check if", "test if", "probe for",
}

// goalRequiresCapabilityEvidence reports whether the goal text demands a
// capability/high-impact outcome rather than a yes/no existence check.
func goalRequiresCapabilityEvidence(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	for _, neg := range capabilityGoalNegativePhrases {
		if strings.Contains(t, neg) {
			return false
		}
	}
	for _, term := range capabilityGoalTerms {
		// 英文词按词边界匹配，不能直接 Contains："rce" 是 "source"/"force"/
		// "resource" 的子串。实测「登记为 ip/host 资产（note source=origin）」
		// 这种侦察目标因此被判成「要求 RCE」，prove_goal 要求 high/critical
		// finding——该目标永远无法证明，任务卡在收不了官。中文词没有词边界
		// 概念，仍用子串匹配。
		if isASCIIWord(term) {
			if containsASCIIWord(t, term) {
				return true
			}
			continue
		}
		if strings.Contains(t, term) {
			return true
		}
	}
	return false
}

// isASCIIWord reports whether s is pure ASCII (letters, spaces, punctuation) —
// i.e. an English term that needs word-boundary matching.
func isASCIIWord(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}

// containsASCIIWord reports whether w occurs in t as a standalone word, where a
// word is delimited by anything outside [a-z0-9_]. t must already be lowercased.
func containsASCIIWord(t, w string) bool {
	for i := 0; ; {
		j := strings.Index(t[i:], w)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(w)
		beforeOK := start == 0 || !isWordByte(t[start-1])
		afterOK := end == len(t) || !isWordByte(t[end])
		if beforeOK && afterOK {
			return true
		}
		i = start + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// goalText extracts the human-readable text from a goal node payload.
func goalText(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return p.Text
}

// goalCriteriaIsDisjunctive 判断目标文本是否表达「任一满足即可」（OR）语义。
//
// criteria 用「；」分隔时，prove_goal 默认按 AND 处理（每条都要有独立证据）。
// 但目标文本写「确认至少 1 个可用漏洞入口（上传 / SQLi / 未授权）」时，criteria
// 的三条是并列候选，任一成立即达成。实测 goal#4 因此永远无法 met：planner 只
// 证明了上传一条，被「仅提供 1 条证据」拒绝，任务卡在收不了官。
//
// 只认明确的 OR 词，不认裸「或」——「A 或 B 都要」是 AND，误判会让目标被提前
// 盖章。宁可漏判（退回 AND 严格校验），不可误判。
func goalCriteriaIsDisjunctive(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	for _, kw := range []string{
		"至少 1 个", "至少一个", "至少 1 条", "至少一条",
		"任一", "任意一个", "任意一条", "之一",
	} {
		if strings.Contains(t, kw) {
			return true
		}
	}
	return false
}

// findingSeverity extracts a finding node's severity from its payload. Finding
// nodes are created with {"severity": ...} alongside the report payload.
func findingSeverity(n *db.Node) string {
	if n == nil || n.Kind != db.KindFinding {
		return ""
	}
	var p struct {
		Severity string `json:"severity"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return strings.ToLower(strings.TrimSpace(p.Severity))
}

// factConfidence extracts a fact node's confidence (observed / inferred) from its
// payload. 非能力型目标的 prove_goal 允许 fact 作证据，但只认 observed/confirmed
// ——inferred 是「据现象推断」，不能当验收依据。
func factConfidence(n *db.Node) string {
	if n == nil || n.Kind != db.KindFact {
		return ""
	}
	var p struct {
		Confidence string `json:"confidence"`
		State      string `json:"state"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	if c := strings.ToLower(strings.TrimSpace(p.Confidence)); c != "" {
		return c
	}
	return strings.ToLower(strings.TrimSpace(p.State))
}

// capabilityEvidenceError returns a non-empty message when a capability goal is
// being proved by evidence that cannot demonstrate the claimed capability.
func capabilityEvidenceError(goal, evidence *db.Node) string {
	if !goalRequiresCapabilityEvidence(goalText(goal)) {
		return ""
	}
	if evidence == nil || evidence.Kind != db.KindFinding {
		return "该目标要求拿到实际能力/高危结果（如 RCE、命令执行、控制权、敏感数据），evidence_id 必须是 high/critical 的漏洞节点；普通 fact（包括「未发现入口」这类否定结论）不能证明此类目标。请先用 report_finding 记录可验证的 high/critical 漏洞，再用 prove_goal 关联。"
	}
	sev := findingSeverity(evidence)
	if sev != "high" && sev != "critical" {
		return "该目标要求拿到实际能力/高危结果，当前关联漏洞的 severity 是「" + sev + "」；必须用 high/critical 的漏洞节点证明，low/medium 信息发现不足以证明能力型目标。"
	}
	return ""
}
