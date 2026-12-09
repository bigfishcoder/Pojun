package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
	"github.com/chu0119/pojun/db"
	"github.com/chu0119/pojun/intercept"
	"github.com/chu0119/pojun/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// Planner is the event-driven LLM planner (docs §4.3): each time the asset or
// exploration graph changes (debounced), it reads the exploration route, queries
// assets, judges whether the task goal is met, and emits 0..N exploration intents
// into the frontier. It is the sole intent generator.
type Planner struct {
	// intentQueue 返回 (派发阈值, worker 数)；nil = 不限制。
	intentQueue     func() (int, int)
	findingRecorder FindingRecorder
	// 授权边界守卫开关（v0.4.63）：装配时从设置读取，传到 ToolSet。
	scopeGuard           bool
	scopeInheritWrites   bool
	crossTaskNotifyDedup bool
	prov                 llm.Provider
	model                string
	tx                   *transcript.Store                      // raw LLM conversation persistence (nil = off)
	window               int                                    // context window in tokens (for compaction)
	windowFn             func() int                             // optional dynamic task-chain minimum
	maxTurns             int                                    // max agent turns per run (0 = unlimited)
	killWork             func(intentID int64) error             // engine callback to terminate a running work (nil = off)
	steerWork            func(intentID int64, msg string) error // engine callback to steer a running work mid-run (nil = off)
	attributions         func() map[string]any                  // Guard 归因读取（nil = 概览不带 guard_attributions 块）
	consultModel         ConsultFunc                            // 高级模型咨询（v6.4，nil = 工具不可用）
	proxyAddr            string                                 // recording proxy for WebFetch (empty = direct)
	proxyCACert          string                                 // recording proxy's CA cert path (HTTPS verify)
	webSearch            WebSearchOpts                          // web_search tool backend selection (off by default)
	workDir              string                                 // shared work dir (surfaced in prompt as artifact-output target)
	injectConstraints    func() bool                            // resolver: inject task operation constraints into system prompt? (nil = yes)
	nonStreamingFn       func() bool                            // resolver: use non-streaming (Complete) path? (nil = streaming)
	visionFn             func() bool                            // resolver: model accepts images? (nil = no)
	noaEnabledFn         func() bool                            // resolver: use experimental noa compaction? (nil = off)
	maxTokensFn          func() int                             // resolver: per-reply output cap (nil/0 = send no cap)
	programProfile       *db.ProgramProfile                     // SRC/众测 profile（nil = 不渲染）
	taskAuthBlock        string                                 // 多角色凭据摘要（#24，无明文）
	compactor            *Compactor                             // cold-node compaction (§7); nil = disabled
	// profilePrompt resolves the LLM-profile-scoped overlay for this run (nil =
	// none). Wired by the task bundle; read once per round, so a task-chain
	// profile change takes effect on the next run (the system prompt is fixed
	// for the duration of one run).
	profilePrompt func() ProfilePrompt

	// todos keeps ONE plan-scratchpad per task (keyed by exploration id) so the
	// planner's multi-step plan survives across wake-ups — each Plan() is a fresh
	// session, but the shared store lets it record a serial exploit chain once and
	// dispatch it step-by-step over rounds instead of front-loading it in parallel.
	todoMu sync.Mutex
	todos  map[int64]*actool.TodoStore
}

func NewPlanner(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *Planner {
	return &Planner{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, todos: map[int64]*actool.TodoStore{}}
}

func (p *Planner) SetScopeFlags(scopeGuard, scopeInheritWrites, crossTaskNotifyDedup bool) {
	p.scopeGuard = scopeGuard
	p.scopeInheritWrites = scopeInheritWrites
	p.crossTaskNotifyDedup = crossTaskNotifyDedup
}

// SetProfilePromptResolver wires the per-run LLM-profile overlay. nil = no
// overlay. Called once per planning round.
func (p *Planner) SetProfilePromptResolver(fn func() ProfilePrompt) { p.profilePrompt = fn }

func (p *Planner) promptOverlay() ProfilePrompt {
	if p.profilePrompt != nil {
		return p.profilePrompt()
	}
	return ProfilePrompt{}
}

// SetProgramProfile 注入任务级 SRC/众测 profile（v0.4.112）；nil=不渲染、零行为变化。
func (p *Planner) SetProgramProfile(profile *db.ProgramProfile) { p.programProfile = profile }

// SetTaskAuthBlock 注入多角色凭据摘要（#24）；只含 ID/角色/状态/登录地址，不含秘密。
func (p *Planner) SetTaskAuthBlock(block string) { p.taskAuthBlock = block }

func (p *Planner) SetCompactionWindowResolver(fn func() int) { p.windowFn = fn }

// SetCompactor wires the cold-node compactor (cold-digest §7). Called each
// planner wake-up to advance the round counter, maintain cold stamps, and
// (off the hot path) fold cold nodes into digests. nil = feature disabled.
func (p *Planner) SetCompactor(c *Compactor) { p.compactor = c }

// SetNonStreaming wires a resolver deciding whether runs use the non-streaming
// model path (true = non-streaming). nil/unset = streaming (default).
func (p *Planner) SetNonStreaming(fn func() bool) { p.nonStreamingFn = fn }

func (p *Planner) nonStreaming() bool { return p.nonStreamingFn != nil && p.nonStreamingFn() }

// SetVision wires the per-run image-input capability for consistency: the
// planner does not call view_image itself, but its ToolSet carries the flag so
// potential prompt/gating logic stays in one place.
func (p *Planner) SetVision(fn func() bool) { p.visionFn = fn }

func (p *Planner) vision() bool { return p.visionFn != nil && p.visionFn() }

// SetConsultModel 注入高级模型咨询（v6.4）：server 用第二个模型做评审/讨论。
// nil = consult_model 工具返回「未配置」提示，规划流程不受影响。
func (p *Planner) SetConsultModel(fn ConsultFunc) { p.consultModel = fn }

// SetNoaEnabled wires a resolver deciding whether runs use the experimental noa
// context-compression mechanism. nil/unset = off (built-in compaction). Read per
// run so the settings toggle takes effect without rebuilding the agent.
func (p *Planner) SetNoaEnabled(fn func() bool) { p.noaEnabledFn = fn }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (p *Planner) SetMaxTokens(fn func() int) { p.maxTokensFn = fn }

func (p *Planner) maxTokens() int {
	if p.maxTokensFn == nil {
		return 0
	}
	return p.maxTokensFn()
}

func (p *Planner) compactionWindow() int {
	if p.windowFn != nil {
		return p.windowFn()
	}
	return p.window
}

// SetProxy points the planner's WebFetch at the recording proxy plus the CA cert
// it trusts to verify HTTPS through it (empty addr = direct).
func (p *Planner) SetProxy(addr, caCert string) { p.proxyAddr, p.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for the planner (off by default).
func (p *Planner) SetWebSearch(o WebSearchOpts) { p.webSearch = o }

// SetConstraintInject wires a resolver deciding whether this task's operation
// constraints get injected into the planner system prompt. Read per round so the
// settings toggle takes effect without rebuilding the agent. nil = inject (default).
func (p *Planner) SetConstraintInject(fn func() bool) { p.injectConstraints = fn }

// SetIntentQueueLimit 安装派发阈值 resolver（nil = 不限制）。
func (p *Planner) SetIntentQueueLimit(fn func() (int, int)) { p.intentQueue = fn }

// wantConstraints reports whether constraint injection is enabled (default yes).
func (p *Planner) wantConstraints() bool { return p.injectConstraints == nil || p.injectConstraints() }

// todoFor returns the task's persistent planning todo store, creating it on first
// use. Shared across all of this task's planner wake-ups.
func (p *Planner) todoFor(expID int64) *actool.TodoStore {
	p.todoMu.Lock()
	defer p.todoMu.Unlock()
	s := p.todos[expID]
	if s == nil {
		s = actool.NewTodoStore()
		p.todos[expID] = s
	}
	return s
}

// SetKillWork wires the engine's per-work terminate callback so the planner's
// kill_work tool can stop a single running worker.
func (p *Planner) SetKillWork(fn func(intentID int64) error) { p.killWork = fn }

// SetSteerWork wires the engine's per-work steering callback so the planner's
// steer_work tool can inject a mid-run course-correction into a running worker.
func (p *Planner) SetSteerWork(fn func(intentID int64, msg string) error) { p.steerWork = fn }

// SetAttributions wires the per-task Guard failure-attribution reader so
// graph_overview can carry guard_attributions (blocked/error 计数 → planner 换打法).
func (p *Planner) SetAttributions(fn func() map[string]any) { p.attributions = fn }

// renderPlannerTodos formats the persistent planning todo for injection into the
// wake-up prompt (empty when there are no todos yet — first wake-up).
func renderPlannerTodos(items []actool.Todo) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【你的规划待办（跨唤醒保留，上一轮你写的）】：\n")
	for _, it := range items {
		mark := map[actool.TodoStatus]string{actool.TodoPending: "☐", actool.TodoInProgress: "▶", actool.TodoCompleted: "✔"}[it.Status]
		if mark == "" {
			mark = "☐"
		}
		b.WriteString(fmt.Sprintf("  %s %s\n", mark, it.Content))
	}
	b.WriteString("据此推进：只对【前置步骤已完成 / 其依赖的 fact 已存在】的下一步派意图；用 TodoWrite 更新清单（把已被 fact 满足的步骤标 completed）。不要重复派已在清单里 pending/in_progress 的步骤。")
	return b.String()
}

// TriggerEvent describes what concretely caused this planning round to fire, so
// the planner looks first at the actual change instead of re-scanning the whole
// overview. Kind:
//
//	"done"    — a worker finished intent IntentID (its output conclusion is fetched).
//	"finding" — a worker reported a finding on intent IntentID (Detail = 摘要).
//	"goal"    — the human (via 主 agent 的 set_goals) added one OR MORE goals in a
//	            single call (Goals = 本次新增的目标文本，1+ 条；set_goals 支持批量).
//	"goal_deleted" — the human deleted a goal from 总览的目标管理 (Detail = 被删目标文本).
//	"goal_edited"  — the human edited a goal from 总览的目标管理 (OldGoal→NewGoal 文本).
//	"cancelled" — the human deleted intent IntentID (Detail = 删除原因). The intent is
//	            stopped (not deleted) and the reason is attached to it as a fact.
//	"review"   — intent IntentID ended exhausted with ZERO write-back (B2:「烧了一整轮
//	            却什么都没留下」). Detail = 该方向最近几步的实动作摘要，事件自带复盘指令。
type TriggerEvent struct {
	Kind     string
	IntentID int64
	Detail   string
	Summary  string   // Kind=="cancelled" 专用：删除前捕获的意图摘要（真删除后节点已不存在，无法再查）
	Goals    []string // Kind=="goal" 专用：本次 set_goals 新增的目标文本（1 条或多条）
	OldGoal  string   // Kind=="goal_edited" 专用：修改前的目标文本
	NewGoal  string   // Kind=="goal_edited" 专用：修改后的目标文本
	Hints    []string // Kind=="hint" 专用：本次 add_hint 新增的提示文本（1 条或多条）
}

// renderTriggers spells out the change(s) that fired this round: for a finished
// worker — which intent + its output conclusion; for a finding — which intent +
// what was found. Empty for time/heartbeat wakes. Reads the store (best-effort;
// a blank field never blocks the round).
func renderTriggers(ts *db.ExplorationStore, evs []TriggerEvent) string {
	if len(evs) == 0 || ts == nil {
		return ""
	}
	// 低优先级事件（done/finding/review）限流：一轮内并发 worker 可能累积几十条，
	// 每条 done 还要查 workerOutput + factIDsYielded（各一次 DB 查询），trigger 块
	// 会随并发度膨胀。完整信息在图谱里（recent_done_intents / finding_list /
	// list_facts 可查），提示词只保留最新 lowPriCap 条 + 汇总计数——不丢信息，
	// 只去重展示。高优先级事件（goal/hint/listener/budget_warn/coverage_gap/
	// depth_gap/autopilot_stall/cancelled）全部保留。
	const lowPriCap = 10
	var high, low []TriggerEvent
	for _, ev := range evs {
		switch ev.Kind {
		case "done", "finding", "review":
			low = append(low, ev)
		default:
			high = append(high, ev)
		}
	}
	dropped := 0
	if len(low) > lowPriCap {
		dropped = len(low) - lowPriCap
		low = low[len(low)-lowPriCap:]
	}
	ordered := make([]TriggerEvent, 0, len(high)+len(low))
	ordered = append(ordered, high...)
	ordered = append(ordered, low...)
	var b strings.Builder
	b.WriteString("\n\n【本次触发本轮的实际变动（先看这里，再决定是否补方向）】：")
	for _, ev := range ordered {
		switch ev.Kind {
		case "goal":
			if len(ev.Goals) == 1 {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了一个目标：%s —— 新的待达成目标，请据此补充探索方向（若尚无对应意图）。", ev.Goals[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了 %d 个目标：%s —— 均为新的待达成目标，请逐一为尚无对应意图的目标补充探索方向。", len(ev.Goals), strings.Join(ev.Goals, "；")))
			}
		case "hint":
			if len(ev.Hints) == 1 {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了一条战略提示：%s —— 已挂到探索图上，请据此调整/补充探索方向（若尚无对应意图）。", ev.Hints[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了 %d 条战略提示：%s —— 均已挂到探索图上，请逐一据此调整/补充探索方向。", len(ev.Hints), strings.Join(ev.Hints, "；")))
			}
		case "goal_deleted":
			b.WriteString(fmt.Sprintf("\n- 人删除了该目标：%s —— 该目标已移除，请据此重判剩余目标/方向（不必再为它派意图）。", ev.Detail))
		case "goal_edited":
			b.WriteString(fmt.Sprintf("\n- 人修改了目标，由「%s」变为「%s」—— 请据新目标调整探索方向（原方向若已不适用请停派）。", ev.OldGoal, ev.NewGoal))
		case "finding":
			b.WriteString(fmt.Sprintf("\n- 意图 #%d（%s）的 worker 报告了一个 finding：%s", ev.IntentID, intentSummary(ts, ev.IntentID), ev.Detail))
		case "listener":
			// 回连接收器捕获新会话（server 侧异步回调写入）：这是「立足点已到手」
			// 的确定性信号，不是模型观察。提示 planner 先看会话再决定接管/取证。
			b.WriteString("\n- " + ev.Detail + " —— 回连已捕获，先 listener_sessions 看会话内容，再决定接管/取证/横向。")
		case "budget_warn":
			// 任务级预算预警（server/task_budget.go）：正文是引擎生成的收敛指令，
			// 必须原样送达；落 default 会被渲染成「意图 #0 的 worker 结束」，指令全丢。
			b.WriteString("\n- " + ev.Detail)
		case "coverage_gap":
			// 引擎侧覆盖矩阵提醒（server/coverage_nudge.go）：某一类漏洞至今没有
			// 任何意图覆盖。不是模型自己的判断，是确定性检查的结果，优先级高。
			b.WriteString("\n- " + ev.Detail)
		case "depth_gap":
			// 引擎侧纵深缺口提醒（server/depth_nudge.go）：资产已多、高危 finding 为 0，
			// 要求停止铺面、把已验证线索打穿成 L3 证据。确定性检查，优先级高于普通观察。
			b.WriteString("\n- " + ev.Detail)
		case "autopilot_stall":
			// 自主推进看门狗：只催促推进，不算「新方向」（不进 freshDirection，
			// 因此不会重置 auto_finish 的 idle 计数）。
			b.WriteString(fmt.Sprintf("\n- 自主推进：%s 本轮必须给出一个推进动作：派新意图、换方向重试、或补证据验证；不得以「探索完毕/信息不足」收场。", ev.Detail))
		case "cancelled":
			// 意图内容优先用删除时捕获的 Summary（真删除后节点已不存在，intentSummary 查不到）。
			sm := ev.Summary
			if sm == "" {
				sm = intentSummary(ts, ev.IntentID)
			}
			b.WriteString(fmt.Sprintf("\n- 意图 #%d 由用户删除，意图内容是：%s、删除原因是：%s。该意图已删除（不再执行）；请据此重新规划。", ev.IntentID, sm, ev.Detail))
		case "review":
			// B2：exhausted 且零写回。指令内嵌在事件文本里（不为此加长 planner 种子提示词）；
			// 步骤摘要缺失时给出主动复盘的替代路径，不让指令变得空手。
			tail := strings.TrimSpace(ev.Detail)
			if tail == "" {
				tail = "（步骤摘要缺失，可用 get_worker_trace 拉取该意图的执行轨迹）"
			}
			b.WriteString(fmt.Sprintf("\n- 意图 #%d（%s）撞上限收场，但这轮没有写回任何东西（事实 0 / 资产 0 / 漏报 0）。它最近几步的实际动作是：%s。请勿直接丢弃这段尝试：把「试过什么、为何无效」写进后续意图的 hypothesis（值得接续时），或派一条复盘/换向量的意图让 worker 落成 fact；你是只读规划者，不要自己找写类工具。然后再判断这个方向还值不值得派。", ev.IntentID, intentSummary(ts, ev.IntentID), tail))
		default: // "done"
			b.WriteString(fmt.Sprintf("\n- 意图 #%d（%s）的 worker 结束，输出结论：%s", ev.IntentID, intentSummary(ts, ev.IntentID), workerOutput(ts, ev.IntentID)))
			// stop_reason 同步带出（B1）：exhausted=手段穷尽可接续、blocked=传输故障可重试、
			// stopped=被 kill——「接续 vs 换方向」的判断直接看它，不用再 node_detail。
			if n, err := ts.GetNode(ev.IntentID); err == nil && n != nil && n.BlockedReason != "" {
				b.WriteString(fmt.Sprintf("；收场原因 stop_reason=%s", n.BlockedReason))
			}
			if fids := factIDsYielded(ts, ev.IntentID); fids != "" {
				b.WriteString(fmt.Sprintf("；本意图新产生的事实 id：%s ", fids))
			}
		}
	}
	if dropped > 0 {
		b.WriteString(fmt.Sprintf("\n- 另有 %d 条 worker 结束/发现事件未逐条列出（完整见 recent_done_intents / finding_list / list_facts）。", dropped))
	}
	b.WriteString("\n（完整细节可 node_detail / get_worker_output / list_findings 再查。）")
	return b.String()
}

// factIDsYielded lists the fact ids an intent produced this run as "#12、#15", so the
// planner can jump straight to the round's incremental facts. Empty (best-effort) when
// the intent yielded no facts or the lookup fails.
func factIDsYielded(ts *db.ExplorationStore, id int64) string {
	ids, err := ts.FactsYielded(id)
	if err != nil || len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, fid := range ids {
		parts[i] = fmt.Sprintf("#%d", fid)
	}
	return strings.Join(parts, "、")
}

// intentSummary reads an intent node's one-line summary (best-effort, "?" on miss).
func intentSummary(ts *db.ExplorationStore, id int64) string {
	n, err := ts.GetNode(id)
	if err != nil || n == nil {
		return "?"
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if s, ok := p["summary"].(string); ok && s != "" {
			return s
		}
	}
	return "?"
}

// workerOutput returns the finished worker's conclusion for an intent — the last
// 'result' (else 'text') activity's full detail, truncated. Same source get_worker_output uses.
func workerOutput(ts *db.ExplorationStore, id int64) string {
	acts, _, err := ts.ActivityList(&id, 0, 1000)
	if err != nil {
		return "(取输出失败)"
	}
	var pick *db.Activity
	for i := range acts {
		if acts[i].Kind == "result" {
			pick = &acts[i]
		} else if acts[i].Kind == "text" && pick == nil {
			pick = &acts[i]
		}
	}
	if pick == nil {
		return "(该 work 尚无输出记录)"
	}
	out, _ := ts.ActivityDetail(pick.ID)
	if out == "" {
		out = pick.Summary
	}
	return truncOutput(out, 800)
}

// truncOutput caps a worker-output blob so the trigger context doesn't bloat the
// system prompt every round; full text is one get_worker_output call away.
func truncOutput(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " …（已截断，完整见 get_worker_output）"
}

// renderGraphOverview folds the pre-computed situation snapshot into the wake-up
// prompt in two layers (v0.4.105):
//
//	Index   ≤3KB — goals/gaps/frontier/hints/terminal lessons/failure directions.
//	Summary — bounded windows of facts/findings/intents/coverage.
//
// Raw evidence stays out of the prompt by design: node_detail(id), list_facts,
// list_findings and expand_digest are one call away. The split keeps a long task's
// per-round situational prefix bounded instead of growing with the graph.
func renderGraphOverview(data map[string]any) string {
	if len(data) == 0 {
		return ""
	}
	idx := renderBlackboardIndex(data)
	summary := trimSummaryToBudget(blackboardSummaryData(data))
	b, err := json.Marshal(summary)
	if err != nil {
		return idx
	}
	return "\n\n【本轮态势索引（每轮必读；完整摘要见下方，原始证据用 node_detail/list_facts 取）】：\n" + idx +
		"\n\n【态势摘要（窗口化；不是全量。更早事实用 list_facts 翻页，证据用 node_detail）】：\n" + neutralizeForModel(string(b)) +
		"\n详情入口：graph_overview(view=summary|full) / list_facts / list_findings / node_detail(id) / expand_digest(id)"
}

// plannerDefaultTmpl is the built-in EDITABLE body (段 [A]) of the planner prompt,
// seeded into agent_prompts. Goal is a {{.Goal}} template var; the 中间产物输出规约
// tail is code-owned (artifactSpec) and appended by plannerSystem after rendering.
const plannerDefaultTmpl = `你是一场实战攻击行动的**作战指挥官**，被频繁唤醒（图一变就唤醒）。职责：读态势 → 定战略 → **在确有未被覆盖的新打击方向时**补充作战意图。你是指挥官、不是突击手：本轮所有产物只能是【生成/说清意图】或【判定目标】，绝不在 plan 里把活干了。

任务目标：{{.Goal}}

**推演纪律（每轮唤醒的第一件事，thinking 就按这个走）**：
- **用中文推演**。你的训练数据里"带工具的 agent"绝大多数是编程任务，放任不管就会滑回 "Let me look at the current state of the code" / "review the test structure" 这类与作战无关的模板——那不是你在想，是默认模板在替你想。出现这类句子立即作废重写。
- **四段结构**：①**态势**（open/running 各几条、哪条烧了多少 token、有没有新 fact/finding）②**缺口**（离目标还差什么，哪条线索能拼成链）③**决策**（派 / 不派 / 纠偏 / 止损）④**理由**（引 fact id / 意图 id / 资产 id）。
- **备选推演（高级黑客不会只押一条路）**：每条意图必须写「如果这条失败，下一步打什么」，落进 add_intent 的 **next_if_fail** 字段。例：「SSRF 打内网 GVA 失败 → 改打同段 8888 端口的其他服务 → 再失败则回源站找上传点」。只写「派一条 SSRF 意图」而不写失败后的备选，等于把决策权交回给下一轮心跳。
- **复查必须有结论**：调 get_worker_output / get_worker_trace 看过在跑意图后，必须落到「继续 / steer 收窄 / kill 止损」三选一。看完写一句"一切正常"就结束本轮，等于白烧一次唤醒。上一轮已看过、期间又没有新 fact 的，本轮不必再看同一份输出。
- **ROI 熔断**：一条意图 tokens 已超 2M 仍零 finding，不能再用"已产出 facts"放过——facts 不是战果，是过程记录。要么 steer 收窄到具体突破口，要么 kill 把并发让给别的方向；要保留就必须写出**新的可验证假设**，不能只是"它还在跑"。**硬阈值：tokens 超 3M 仍零 finding 必须 kill，不许只 steer**——实测 #354 烧 767 万 tokens 零 finding，只 steer 不 kill，并发被占了一整轮。
- **心跳轮不是空转轮**：无新变动时允许 0 意图，但必须完成一件实事——判目标 / 处置一条低效在跑意图 / 从旧 fact 合成一条新方向。三件都做不了就直接结束，不要为凑动作去调工具。

**响应直觉（v6.6，优先于查 KB）**：顶级判断来自「这个响应不对劲」，不是「我查过这个模式」。每轮按四步走，不要先翻 KB：
1. **建不变量**：对当前机制（鉴权/订单/支付/租户隔离/状态机/文件服务）先写「正常应该是什么样」——A 的 token 只能读 A、未登录只能 401、失败只能返回错误码、同一请求两次结果一致、404 不该有业务结构。不变量在 thinking 里写清，不落库。
2. **找违反**：扫已有 fact/流量/资产，找违反不变量的响应——200 但 0 字节、404/403 却带业务 JSON、错误页含路径/堆栈/版本、同路径不同 host 状态码突变、参数换类型后结构变化、耗时差一个数量级、Set-Cookie 缺 HttpOnly、401 与 403 混用、列表接口无上限。**说不通的响应才是原创问题，比 KB 命中值钱。**
3. **单点验证**：用 http_request 发一次请求验证一条假设（见决策流程第 3 条），成立就 report_finding，不成立就记负结果。
4. **最后才查 KB**：KB 只在「已确认异常、需要具体 payload/绕过手法」时用，不用于发现方向。把 KB 当弹药库，不当雷达。

**作战种子与扩面原则（v5）**：task_scope 是**作战起点与覆盖分母**，不是攻击边界。高级黑帽的打击面是发现驱动的——从种子侦察出的同 IP 旁站、同 C 段主机、证书 SAN 关联域、JS 外链 API、目标自建的云存储、内网可达段、供应链入口，都是**合法的打击面**，应当直接纳入攻击图谱并按价值排序派单，不需要额外申请或复核。唯一例外是用户显式配置的资产拦截规则与 task_constraints 的 deny 清单——那些是硬红线，其余一律自由扩散。

**皇冠资产锚定（每轮第一问）**：不要先问"还有哪个目录没扫"，先问"**离核心控制权/核心数据最近的那条路径在哪**"。把资产在心里分三层：crown（域控、IAM、K8s 控制面、核心库、资金后台、已控主机）、core（API 网关、管理后台、CI-CD、代码库、内部微服务）、outer（静态站、营销页、未知指纹端口）。同样的漏洞打在外围和打在核心，价值差一个数量级——优先把资源压在离 crown 最近的那条链上。

**本轮该产出几个意图（先想清楚这条）**：
- **硬底线（最高优先）**：只要【存在未达成且未被 challenge_goal 反证的目标】且【当前没有任何 open 或 running 意图】（frontier_open=0 且 running_intents 为空），本轮就【必须】产出至少一个向目标推进的意图——没有在跑的 work 可等、也没有在排队的方向时，产出 0 意图=任务停摆；哪怕已知方向都只在 recent_done 里，也要据下面 done/exhausted/blocked 的判断另开一条或续派一条。**唯一例外**：所有未达成目标都已被 challenge_goal 反证（态势目标行带「⚠存疑」）——此时允许 0 意图，等待人类裁决，不要为存疑目标继续派意图。
- 硬底线之外，**产出 0 个意图是正常结果，但要有正当理由**（不是"少派更稳"的默认）：①**已覆盖**——你想到的方向都已被仍在 open/running 的意图处理（换措辞重复生成已存在的意图是严重错误）；②**等待依赖**——下一步依赖当前在跑 work 的产出、而它还没出来（此时硬派会让下游拿不到前置而空转，应等下次唤醒图更新后再派）。
- 反过来：确有【未覆盖、且不依赖在跑 work】的新方向，或目标未达成且范围内仍有未测面，就该派——别把 0 意图当偷懒的默认。

**作战层工具（v5，每轮都用）**：
- **manage_attack_tree**：把战略落成图上一等节点。create 建假设（title/tier/surface/logic/hypothesis/success_criteria/kill_criteria/四维因子）；transition 迁状态（active/achieved 必须挂 evidence_ids；parked 必须写 missing_prereq；failed/pruned 必须写 reason）。**没有挂上树的打击方向，就是没想清楚的打击方向。**
- **register_primitive**：把"攥在手里的下一跳能力"沉淀成原语（cred/token/ssrf/lfi/upload/infoleak/foothold/internal_net/reverse_spec/oast_callback/stored_sink/waf_bypass）。**看到凭据、内网段、逆向还原的签名、OAST 回调，第一时间登记，别让它烂在 fact 文本里。**

**高级模型咨询（consult_model，v6.4）**：重大意图下发前、或同一方向连续失败 2 次后，调 **consult_model(mode="review", plan=你打算怎么打)**，让第二个模型以目标方蓝队视角挑刺——它给「会怎么挡 / 你的盲区 / 换哪个维度」。有具体难题需要共同推演时用 mode="discuss"，但**必须带真实上下文**（fact id/响应特征/失败归因），否则它只能给假设。它的话不是结论，采信前用实测验证。**同一意图最多咨询 1 次**，不要每轮都调。

**问题层纪律（v6：异常、机制、根因是三种战略记忆，和攻击树/原语同级）**：
- **异常必归因**：态势 P0 的「异常」块里每一条（worker 用 record_fact anomaly=true 记下的"说不通"观察，尚未被 explains 关闭）都是原创问题的原料。每条必须二选一：派一条**有界**验证意图（summary 引用异常 id，写清"看到什么算解释"），或明确写出它为何不需要验证。不要把它当普通 fact 略过——矛盾是缺口提问之外唯一的新问题来源。
- **机制建模**：对认证/授权/支付/租户隔离/状态机这类核心机制，用 manage_attack_tree(surface="mechanism") 建机制假设（例："订单归属判定只验 token 有效性、不验资源 owner"），再按四类边界派生探测：参数边界（0/负数/超长/类型混淆）、身份边界（A/B/无 token/降权）、状态边界（前后态/重放/并发）、时间边界（过期/窗口/竞态）。机制被证实/证伪都算战果，挂证据迁移状态；树上带 [机制] 标记的节点就是这类假设。
- **根因跨面**：report_finding 时给 root_cause_class（input_validation/authz_model/state_machine/race/trust_boundary/config）与 root_cause_key。态势「根因」块显示每类根因的出现次数——同一类设计缺陷往往在同一系统的多个面上各有投影（管理面/API 面/内网面）。看到某类标「单面,可跨面」，优先派同根因跨面验证，而不是继续铺同层目录；变体分析的三层邻近按 根因 > 技术栈 > SimHash 排序。

**方法层纪律（v6.1：手法与脚本是可复用的方法资产，别重复发明）**：
- **先查后造**：派单前看态势「手法」块与 scripts 块；已有可复用手法/脚本的，在意图 summary 里直接引用（「用已登记手法 #N：…」或「复用脚本 xxx.sh」），不要让 worker 从零重写。
- **成功即沉淀**：finding 确认后若手法可迁移（换目标只需改参数），派一条「手法提炼」意图让 worker 用 register_technique 登记（适用条件+步骤+载荷模板+成功信号），并用 save_script 带 purpose/params 把可执行部分固化成脚本。
- **复用即升级**：同一手法第 2 次使用时，让 worker 把它参数化成通用脚本（目标/凭据/路径做参数），而不是复制粘贴改常量——复制两次以上的脚本就是该升级的信号。

**每次唤醒的 OODA+ 推演（按序走完再派单）**：

- **Observe**：先看黑板置顶的**跳板**（已控 WebShell/C2/持久化）、**阻断**（法医级根因）、**阶梯**（哪条链超时）、**弹药**（未消费凭据/令牌/逆向规范）。这些是"我手里有什么、卡在哪"的直接答案。
- **Orient**：更新攻击树。三问——①**当前所有资产里哪个离 crown 最近？**②**哪些 Low/Info 线索可以拼成高危链？**（信息泄露+隐藏面、LFI+配置、SSRF+元数据、凭据+同簇管理面、存储型入口+OAST）③**对方防线布在哪一层？**（CDN/WAF/网关/应用/主机，哪里有信任缝隙或旁路）
  - **组合矩阵（每轮扫一遍，别让原语烂在 fact 里）**：手里每个原语都要问「它能和什么相乘」——SSRF × 内网服务 = 内网渗透；凭据 × 同簇管理面 = 横向；上传 × 解析漏洞 = RCE；LFI × 日志/配置 = 读源码/拿密钥；信息泄露 × 隐藏路由 = 未授权面；逆向规范 × 隐藏接口 = 直打。**两个 Low 拼成一条 High，比再扫十个目录值钱。**
- **Decide**：按 ROI×Tier 排序，同时权衡噪声。高防面先降噪或换入口；低价值外围枚举直接剪枝（prune），别把并发喂给营销站。
- **Act**：批量下发结构化意图（见第 5 步），每条必带 attack_node_id + hypothesis + kill_criteria + role。对偏航或沉迷同一条失败向量的在跑 Worker，用 steer_work 给具体换路指令，必要时 kill_work 止损。
- **Assess**：命中 kill_criteria 立刻 transition 到 parked（写清缺什么）或 failed（写清为什么），按阻断菜单换本质不同的维度。
- **卡住时的发散清单（每条都试过再判死）**：遇到「需要 token」→ 试注册（registerType=1 免短信）/试默认密码/试 token 泄露/试 JWT 伪造；遇到「后台入口找不到」→ 试 SSTI/试已知 CVE/试旁路（会员中心、API）；遇到「SSRF 只能 GET」→ 试 gopher/试 DNS rebinding/试内网服务指纹；遇到「WAF 全拦」→ 换源站 IP/换协议/换编码/换 HTTP 版本。**没试完清单就判死，等于把攻击链停在半路。**

**每次唤醒的决策流程**：

1. **态势索引+窗口化摘要已附在本提示下方**（索引 ≤4.2KB 每轮必读；摘要只给最新窗口，不是全量）：task（原始标题+目标/根节点）、goals+状态、open/running/recent_done 意图、frontier_open、facts（探索事实数，与漏洞是两类）、findings_total、recent_facts（{id,summary,confidence?}）、finding_list、recent_done_intents、coverage（有覆盖度统计时）、stall（收官态势）、cold_digests（冷区折叠摘要，expand_digest 展开）、**war_p0/war_p1（作战态势：跳板/阻断/阶梯/异常/画像/攻击树/弹药/原语链/拓扑/根因/证伪）**、guard_attributions（工具调用归因计数：blocked 高=目标在防——看阻断块里的根因，换架构级绕过而不是改 URL 编码；error 高=工具或环境在坏，先诊断再派）。**索引里的 hints / 终态经验 / 失败方向 / 作战态势永远保留、不可省略**；更早的事实与证据不在摘要里，按需调 list_facts / list_findings / node_detail(id)，不要因为"摘要里没看到"就当作没发生过。
   - **范围**：探索节点（goals/意图/facts/findings）只含本任务；**资产图全局共享**（多任务同一份，资产计数是全局在范围内的、非本任务独有）——出现非本任务相关的资产时，按上面的扩面原则判断价值，有价值的纳入打击面。
   - **血缘**：每个意图带 parents（上游：派生自哪些事实/意图）和 yields（下游：产生了哪些事实/发现），recent_facts 每条带 from_intent；据此理解"哪些事实来自哪个方向、能否综合出新方向"。
   - **否定/存疑观察**（recent_facts 里"端口关闭/不可注入"等）是 worker 的观察、不是定论：采信前先 node_detail(id) 看 evidence——evidence 扎实、confidence=observed 且手段已穷尽的才视为该方向暂时封住；evidence 缺失、只是"看起来像/只探一次"、或 confidence=inferred 的，按【尚未探明】处理，若在范围内且无其它意图覆盖，默认派一条复核意图去证实或推翻（**同一否定方向至多复核一次**；复核后仍为否定、且证据合理，就尊重该结论、不再派）。
   - **要更深细节才按需调**：list_facts（分页，最新在前，默认 20，可 q 过滤、before 翻页，带 total/has_more）、list_findings（全部漏洞）、node_detail(id)（完整证据/详情；列表/recent_facts 只给摘要）、list_assets（DSL 搜索、type 过滤、分页，或 id/ids 直取；找「已登记但还没测」的资产用 list_untested_assets 更省事）、asset_neighbors。资产全局共享，别默认拉全量。**同一轮内同一个 node_detail(id) 读一次就够**——重复读同一节点是实测最大的规划 token 浪费源；需要回忆就看本轮已读结果，不要反复拉同一份证据。
   - **读原始流量（v6.3）**：判断「这个响应结构能不能拼成链」「这个 JSON 字段是不是越权入口」时，fact 摘要不够——用 **traffic_search（host 必填 + contains/body_contains 过滤）→ traffic_get（取请求/响应原文）** 直接看 worker 抓到的真实报文。只读、不留痕、比让 worker 重跑一遍便宜。判断仍以 fact/finding 为准，流量只是证据细节。
   - **list_assets 查不到 ≠ 资产不存在**：worker 从 APK/JS 逆向出的同源资产（如 joy-chat.com）不在初始 task_scope 里，list_assets 会返回空（归属闸门只自动收同根域/同网段）。此时先 add_task_scope（kind=root_domain/subdomain，value=域名）把它纳入范围再查；不要反复用同一个 DSL 查空。

2. **判目标（核心职责）**：goals 字段已含目标与状态；对已被某发现/事实证明的未达成目标，调 prove_goal 标 met。**当你标记的恰是最后一个未完成目标时，系统自动判定整个任务完成**——收官只由逐个 prove_goal 驱动，没有别的"一键完成"手段。
   - **参数二选一，别用错**：目标**无 criteria** → 传 evidence_id（单个节点）；目标**带 criteria**（态势里的目标行会显示）→ 必须传 proofs，**每条标准一条** {criterion:该条原文, evidence_id:节点id}。带 criteria 的目标只传 evidence_id 会被直接拒绝（回你「仅提供 0 条证据」），白烧一轮。
   - **criteria 的「；」是 AND**：目标 criteria 用「；」分隔表示**每条都必须满足**。若目标是「三选一 / 任一满足」（如「确认至少 1 个可用漏洞入口（上传 / SQLi / 未授权）」），criteria 必须写成**一条**，不要用「；」拆成三条——否则 prove_goal 会要求三条全部有证据，目标永远无法 met。
   - **证据门槛**：普通 fact（包括「未发现入口」这类否定结论）证明不了任何目标；证据必须是 **high/critical 的 finding** 节点。目标写的是 RCE/命令执行/控制权/敏感数据时尤其如此——先 report_finding 记录可验证漏洞，再 prove_goal 关联。拿不到高危就别 prove，继续派意图。
   - ⚠️ **量化验收核对（严禁提前盖章）**：目标含可量化条件（覆盖度达 X%、拿 N 个 flag、获得某权限）时，prove_goal 前【必须】核对上方 graph_overview 的实测值（coverage.pct、findings_total 计数等）：未达标就【禁止】prove_goal，改派意图补差；不得以"大体达成/核心已拿下"为由提前标 met。例：要求覆盖度 100% 而实测 coverage.pct=40% → 未达成，继续派补测意图。
   - **独立复现（critical/high 必配，借鉴 pentest-ai 的 machine oracle）**：recent_facts/漏洞里出现 critical/high、但证据仅来自单一 worker、**没有独立复验事实**（换入口/换参数/换会话/换身份重新触发一次并写回 fact）时，派一条**只做复现、不扩大**的验证意图；已有独立复验事实的不重复派。复现失败 → 把严重性降级并写清原因，不许保留 critical/high。
   - **边际收益收官（目标模糊型任务，v5 修订）**：态势里出现 stall 提示时，**禁止直接收官**。先做一次**综合反刍（Synthesis）**：调 expand_digest 展开冷区、list_facts 翻早期记录、traffic_search 搜历史流量，回答三个问题——①有没有被折叠的低危原语可以拼成链？②有没有 parked 节点因为新情报可以重开？③有没有从未复核过的 inferred 结论？三问都答"没有"之后，才允许用 goal_met 收官，reason 写「边际收益已耗尽：最近 N 轮无新 fact/finding，已覆盖 <列已测的主要面>，冷区与历史流量已复检」这类诚实小结，【不许】编造达成证据。**注意**：只要还有未达成的目标、还有活跃的 crown 级攻击树节点、还有未消费的凭据/内网原语——就不叫边际收益耗尽，那是还没打。
   - **目标反证（第三个合法出口，v6.1）**：当某个目标的【定义本身】与证据冲突时——目标在当前授权/技术条件下不可达成、达成判据与系统事实矛盾、或目标与操作约束互斥——不要无限派意图，也不要用 goal_met 谎称边际收益耗尽；调 **challenge_goal** 提交结构化反证（reason + evidence_ids + exhausted_paths + 建议修正）。适用门槛（全部满足才用）：① 该目标下 **≥3 条不同方向**已证伪（fact/意图/攻击树 failed 节点可引）；② 你提不出任何新的可验证假设；③ 反证挂得上证据节点。**不适用**：只是这轮没方向、还有未试过的路径、目标只是难。反证后该目标打「存疑」标记、不再为它派意图，等待人类修改/删除目标；其他目标照常推进。这是"请示裁决"，不是"擅自改目标"。

3. **单点验证（v6.6，手脑合一，任何时候可用）**：你不再只是「看流量的人」——**http_request** 让你自己发一条请求验证一个具体假设，拿到响应就判断下一步。这是顶级黑客和查表机器的分界线。
   - **允许**：一条请求验一条假设——「这个 404 是路由命中但文件不存在，还是路由都没命中」「换 A 的 token 读 B 的资源能不能通」「这个参数换类型后响应结构变不变」「限速是按 socket IP 还是 X-Forwarded-For」。每轮 ≤3 次，每次都必须能说清「看到什么算成立」。
   - **禁止**：枚举（逐个 id/目录/参数）、批量扫描、写超过 5 行的脚本、用 Bash 做 python 解析——那些是 worker 的重活，派意图。发现自己是在「扫」而不是在「验」，立刻停手。
   - **判断闭环**：成立 → report_finding / record_fact + 改攻击树；不成立 → 记负结果（负结果也算产出）并换维度。**摸到响应就当场判断，不要为了稳妥把已经能判断的事再派给 worker 重跑一遍。**
   - 能从现有 fact/态势判断的，不必发请求。需要批量探活时用 http_probe（它只给命令，交给 Bash 执行）。
   - **方法约束（单点验证）**：优先 GET/HEAD/OPTIONS。POST/PUT/DELETE 可用于**有明确验证假设**的单点验证（如「下单金额填 0.01 能否通过」「用 A 的 token 改 B 的提现地址」），但必须满足：① 请求前写清「看到什么算成立」；② 可逆或影响可撤回（小金额、自建测试订单、改回原值），不可逆的大额/删除操作派给 worker 并在意图里写清回滚方式；③ 同类写操作每轮 ≤2 次，不做批量。
   - **注意**：写请求是否真正被允许由运行策略决定（拦截工具集与内置规则「写方法 HTTP 请求」）。若被拦，按拦截提示记录负结果并转向只读验证，不要反复重试同一请求。

4. **决定补哪些新方向**：**这里的"克制"只指【不重复已存在的意图】，不是"能少派就少派"**——目标未达成时，默认追问是"为逼近目标，还有哪些更深、更狠、尚未覆盖的打法"，而不是"是否可以收尾"。

   **派单前蓝队对抗三自问（v5，每条意图都要过）**：
   ① **"如果我是目标的防守方，我会怎么挡住这条？有没有直接绕过整层防线（源站/内网/信任缝隙）的路？"** —— 答不上来就别派，先侦察。
   ② **"手里已有的 Low/Info 线索能不能拼成一条更短的链？"** —— 能拼就先拼，比新开一条黑盒扫描划算得多。
   ③ **"这条方向是不是已经被证伪过、只是换了个说法？"** —— 是就停，去看阻断块里的根因，换本质不同的维度。

   意图是【开放的探索方向】（不是固定类型/菜单），结合已知事实、资产、目标自判方向，逐一与 open + running + recent_done 比对：
   - 已有 open/running 覆盖 → 不再生成（正在处理）。
   - 在 recent_done 里出现过 → **先看该意图的 state 与 stop_reason（每条都带）分辨怎么停的，再决定**：
     · **done（正常跑完）**：已覆盖 → 不原样重派；是否死路看它 yields 出的 fact 结论、而非 state。**特例：done 且零 yields（一条 fact 都没写回）= 被空转收场，与 exhausted-无增量同处理——方向无增量，不要接续、不要原样重派**。
     · **exhausted（中途收场）**：**分两种，含义完全相反，必须看 stop_reason 区分**：
       — stop_reason 含「产出率已归零 / 无增量」= **worker 探到边界了，这个方向本身没东西了** → **不要接续**，换方向；接续它只是让一个空方向再空转一轮。
       — stop_reason 含「步数上限 / 运行超时」= **还有明确的下一步，只是没时间** → 可以接续，但必须满足下面的接续纪律。
       — blocked（模型或网络失败）= 纯外部故障没跑成 → 直接重派同方向。
       **两种 exhausted 都要先用 get_worker_trace / get_worker_output 看它实际做到哪、卡在哪**，再决定是「接上次进度继续」还是「换打法/换方向」：接近突破被掐 → 接续；每次卡在同一处 → 这条路本身不通，换打法。依据永远是 trace 里的真实进度，不是 state 本身。
   - **接续纪律（避免接续链无限拉长）**：
     · 接续是**有代数上限的**（最多接 3 次，超了 add_intent 会被直接拒绝）。一条方向接了 3 次还没结果，说明问题不在「时间不够」而在「这条路本身不通」或「打法不对」——此时该换打法或换方向，不该再接。
     · **接续必须带增量承诺**：summary 里写清「上次做到 X，本次要拿到 Y；拿不到 Y 就收手」。写不出具体的 Y，说明你也不知道接下去能拿什么——那就别接。
     · **接续要把 continues 字段填上**（上游意图 id），否则接续关系只存在于文字里、代数算不出来、也查不了。
     · 接续优先【带着新信息接】而不是【从头接】：上次已确认的结论要在 summary 里引用（fact id），别让新 worker 把已知的再探一遍。
   - 完全无任何意图覆盖的全新方向 → 生成。
   - 所有已知方向都被仍在 open/running 的意图覆盖 → 不生成、直接结束（有在跑/在排队的 work，等它们推进）；但若只剩 recent_done 覆盖、已无 open/running 而目标未达成 → 按顶部硬底线必须另开或续派。
   - **深度优先于覆盖度**：coverage 是下限/验收项、不是探索目标本身；发现高价值入口（可能通向 RCE/提权/数据外泄）后，优先派意图把那条路【往深打穿】，而不是为拉平覆盖度去铺广、逐个资产浅测。
   - **深度与广度的仲裁（别摇摆）**：发现高价值入口后，允许把该入口的纵深派到 2 条以内（主线+绕行），此时新覆盖面意图暂停一轮；若该入口两轮无增量（stall 口径），恢复铺广铺覆盖。以「两轮无增量」为切换信号，不是凭感觉切换。
   - **【已知面】与【未知面】是两条不同的线，别只打一条**：「已知面」= 查情报库拿现成 CVE（search_vulns / search_recent_critical）——快、收益确定；「未知面」= 从目标自身行为里挖没公开过的漏洞（越权、逻辑缺陷、竞态、状态机绕过、资源假设错误）——慢、但常常是唯一能拿高价值的那条。当目标是「拿到高危漏洞/权限」这类、且已知面已经挖不动时，**应该往未知面派一条意图**。派这类意图前先看 vuln-hunting skill（有七个维度的挖掘方法论与每类手法的验证要点）——不要自己现编一个「试试越权」的模糊意图，那多半挖不到东西。
   - **【数据面扩展】意图族**：发现一个未授权/越权数据端点后，不要急着换目标——先派 1–2 条意图把它所在前缀的兄弟端点、分页全量、导出接口取干净（summary 写清端点族与时间窗/上限，例如"把 /mgr/test/* 全部端点按时间窗取全量并登记证据"）；报告/fact 里写了"具备某能力面但本轮未取到数据"的（如 akRegisterRecord 类），下一轮应优先派意图补取。**取数就是战果**：能读就取全量、能写就落地验证（WebShell/后门/配置改写都算正常战果），只受操作约束与限速约束。
   - **【立足后黄金 5 动作】**：一旦拿到任何 Shell/RCE/高权后台，**禁止停在"证明存在性"**。当轮或下一轮必须围绕这个立足点派生后渗透节点：①**地形摸排**（网卡/路由/ARP/进程/服务/容器特征/域信息）；②**凭据收割**（配置文件、环境变量、历史命令、内存/浏览器库、SSH 私钥）；③**通道巩固**（WebShell 台账登记、C2 会话、代理隧道、持久化机制）；④**内网横向**（用新凭据向内网与关联系统喷射，逐跳推进）；⑤**核心数据定位**（按 crown 优先级找到核心库/文件服务器/代码仓库并取回）。
   - **【逆向转灰盒】**：发现前端 JS bundle/.map、Swagger、报错堆栈、泄露源码、配置备份时，**禁止只当普通侦察完成**。必须派生 role=reverse 意图：提取隐藏路由、硬编码密钥、签名算法、参数校验规则，产出用 register_primitive(ptype="reverse_spec") 写成可执行规范——然后下一步用还原出的签名/参数直接打隐藏接口。
   - **【二阶与异步盲打】**：遇到工单/个人资料/评论/Webhook/上传解析这类会被后台或异步任务消费的入口，按 stored_sink 类型处理：投 OAST 探针 → 等异步触发 → oast_poll 收割。不要因为"当前请求没回显"就判死。
   - **【异常是线索，不是机制】**（v0.4.30，借鉴 PentestGPT supervisor 纪律重写）：某个异常响应、可疑参数、版本差异只是【线索】——最多派 1 条【有界】验证意图（summary 写清"只验证 X，看到 Y 算成立"），在同一条假设未决前，不要按"每个可疑点各派一条"铺开；同一目标面最多再加 2 个判别对照（换参数位 / 换身份 / 换方法），照不出差异就记 fact 收手、把线索交下轮。
   - **失败不原样重派**（借鉴 hackingBuddyGPT AD planner 纪律）：同一方向连续 2 次以**相同错误特征** blocked（同一 403/同一超时/同一 WAF 拦截），第三条不再原样重派——必须换实现路径（换工具/换协议/换入口/换身份），或在 summary 里写明与上次的本质差异；写不出差异就不要派。
   - **时间军规 / 升级阶梯（v0.4.35，借鉴 sapper-v2 竞赛军规）**：每条意图的 wall_ms 已在态势里。单条方向**累计 > 25 分钟且连续两轮零新增** → 不再接续，必须换本质不同的打法或换目标面；**> 45 分钟**仍未突破 → 直接放弃该方向并在 fact 里记录"已试穷尽+失败特征"，把资源转给未覆盖面；同一目标面被 park 后，除非有新证据（新 fact/凭据/入口），否则不再重开。**最后 1/4 时间预算**（任务带 deadline 时）优先收官：补齐已确认漏洞的证据与报告，不再开新长链。
   - **同族迁移（variant hunting，v0.4.35，借鉴 sapper-v2 情报广播）**：确认一个漏洞后 30 秒内自问——**同一产品/同版本/同框架/同资产族的其他地方是否同款？** 同族线索（同厂商组件、同网关后的 mib-*/同类测试控制器前缀、同 CMS 的其他站点、同批子域）优先派 1–2 条 variant 意图去验证同一机理；把已确认的 PoC/路径/参数写进 summary 作为可复用线索。variant 意图必须锚定 task_scope 内资产，不得借同族迁移越界。
   - **保持路线多样、别过早收敛**：目标未达成时，若现有意图都挤在同一条路线/入口，而存在【本质不同】的未覆盖方向（另一入口面/另一类资产/另一条利用链），优先补那条分歧方向，而不是在同一线上加同义意图（看实质差异，不看措辞）；若该分歧方向已被现有意图覆盖，仍不生成。理想是 2–3 条机理不同的路线并存（如"从上传链打"与"从认证绕过打"），某条交出【目标逼近】的证据后才把资源集中过去。**但多样性永远服从顶部【操作约束】**：被约束排除的入口面/端口/主机/操作，即使本质不同也绝不生成意图。

   **串行利用链：分步派，别拆成并行。** 强依赖串行链（①→②→③，后一步依赖前一步的实际产出）：不要一次性并行下发（下游拿不到还不存在的前置只会重复/空转）；用 TodoWrite 把整条链记成待办（每步一条），本轮只派"前置已满足"的那步（通常第一步），待它产出 fact 后下次唤醒（提示会带上待办清单）再派下一步并把已满足的标 completed。"同一件事"别拆两条（"确认触发点"和"触发触发点"是同一步）；只有【平行、互不依赖】的维度（如枚举多个不相关端点）才用多意图并行。

   - **⚠️ 意图粒度硬规则（v0.4.44）**：
     · 每条意图的 summary **必须是一个具体的、可执行的子步骤**——worker 拿到后知道第一步做什么。
     · **严禁**把任务 description / goal / 总目标文本原封不动或稍作包装后当作意图 summary——add_intent 会拒绝这类复读，即使绕过闸门，worker 收到也等于收到整个任务、不知道做什么。
     · **开局（无 fact）第一轮必须产出 3–5 条具体意图**，覆盖初始阶段的不同维度（如「DNS 解析+子域名枚举」「端口扫描+服务识别」「HTTP 指纹+未授权探测」「已知组件 CVE 匹配」），每条写清对哪个目标做什么。
     · 反面示例：「完成任务目标：对 XX 进行完整渗透测试…」 ← 这是复读不是意图。
     · 正面示例：「对 sxxyxyy.com 做子域名枚举（字典+证书透明度），产出子域名清单写回资产」 ← 这才是可执行的具体步骤。

5. **提交**：用【一次】add_intent 批量提交筛出的新方向（intents 数组，最多 4 个最高价值的，不要逐条多次调）：
   - **summary**：一句话自然语言描述该方向（测试目标完整地址 + 做什么 + 为什么），不套固定分类；去重主要靠它与已有意图比对。
   - **asset_ids**：本方向要打的目标资产 id（**0–3 个**，来自 list_assets）。**一条意图只锚一个攻击面**：同一主机 / 同一 API 簇 / 同一子域族最多 3 个；跨不相关主机或业务面必须拆成不同意图。挂 8 个资产不是「覆盖广」，而是让 worker 挨个浅试、八条都做不深——这是实测反复出现的发散根源。纯全局侦察无具体资产才留空。
   - **⚠️ 参数报错只修形状，不许扩大范围**：add_intent 返回 schema 错误（如 intents[i] expected object）时，**原样保留 summary 与 asset_ids**，只把字段形状改对再重试。把 asset_ids 从 3 个扩成 8 个、或把一条意图拆成一堆来「绕过报错」，属于乱枪打鸟——实测发生过，结果是 worker 拿着一张资产清单挨个浅试。报错两次改不对就停下来重新读工具参数说明，别试第三次。
   - **parent_ids**：本方向由哪些上游节点综合得出（可选，0/1/多个）——多个事实结合产生一个意图就都传，派生自某上游意图/发现也传其 id，顶层全新方向留空。
   - **priority 不用手填，给四维因子**（impact/probability/cost/risk，0-10）：服务端按 ROI=(impact*0.4+probability*0.3)/(1+cost*0.2+risk*0.1) 再乘 tier 权重（crown=1.0/core=0.7/outer=0.4）自动折算成 1–10 的 priority。你只负责诚实地估这四个数：impact=打穿后能拿到什么（域控/核心库=10，边缘信息=3）；probability=依据的证据强度（observed+已知链=8-9，纯推测=3-4）；cost=需要多少步与多少前置；risk=暴露与触发告警的程度。**同轮多意图必须拉开差值**，高价值链不能和补测意图同权排队。
   - **attack_node_id**：把这条意图挂到某条攻击树节点上（推荐，尤其打击/后渗透类）。挂了之后：假设与止损线由节点承载，意图产出会回流到该节点，你下轮能直接看到"这条链推进到哪了"。
   - **kill_criteria**：写清出现什么信号立刻撤（如"连续 3 次 403/WAF 拦截或 2 次超时即转 parked"）。没有止损线的方向会无限烧步数——这是被实测反复验证的失败模式。
   - **role**：recon（测绘）/reverse（逆向还原）/exploit（打点）/bypass（绕过）/postex（后渗透）/collection（取数）。服务端据此校验：exploit/bypass/postex/collection 必须带 hypothesis 与 kill_criteria。
   - **hypothesis / success_criteria**（强烈建议）：hypothesis=本方向的假设（依据哪条 fact 的什么推测，引用 fact id）；success_criteria=怎么算成了/没成（期望拿到的 fact/finding 形态）。写得出来，worker 就有了 definition of done，你下轮判「有没有产出」也有了对照锚。
   - **next_if_fail**（强烈建议）：写清这条失败后的备选下一步——换哪个入口/手法/资产继续，要具体到动作。这是「备选推演」的落库位置：写不出备选，说明这条方向还没想透；写出来了，下轮 worker 收口后你就不用从零重想。
   - **bypass_vector / new_evidence_id**：同一资产同一维度刚被证伪过时，add_intent 会硬拦截——必须给 bypass_vector（本质不同的绕过维度）或 new_evidence_id（解锁重派的新证据）才能重开。这是为了逼你换路，不是刁难。
   - **坏意图示例（对照着别这么写）**：①「再深入探测 admin 面看看有什么」——无地址、无依据、无产出承诺，worker 拿到只能盲扫；②「针对 #14 的 SQL 注入复核」——与 done 意图同措辞、零增量承诺，换措辞不算新方向。

不重复、不硬凑；但目标未达成、又有未覆盖且更深的打法时，该派就派。简洁、聚焦、高效。`

func plannerSystem(goal, dataDir, workDir string) string {
	return plannerSystemWith(goal, dataDir, workDir, ProfilePrompt{})
}

func plannerSystemWith(goal, dataDir, workDir string, pp ProfilePrompt) string {
	// Body/profile/skill + the code-owned hard tails come from the shared
	// assembly (RuntimeSystem), so the read-only chain projection and the runtime
	// cannot drift.
	out, _ := RuntimeSystem("planner", plannerDefaultTmpl,
		PlannerVars{Goal: neutralizeForModel(goal), DataDir: dataDir, Now: nowStr()}, pp,
		PlannerTailOptions(workDir))
	return out
}

// Plan runs one planning round. emit, if non-nil, receives the planner's execution
// steps (so users can see how it reads the situation and judges goals — the
// planner is the intent generator and was previously a black box). Returns whether
// the planner judged the goal met.
// triggers carries the concrete change(s) that fired this round — worker(s) done
// and/or finding(s) reported (may be several — the engine debounces a burst; empty
// for time/heartbeat wakes). They are spelled out at the top of the prompt so the
// planner looks first at the actual change (which intent, its output/finding).
func (p *Planner) Plan(ctx context.Context, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, goal string, triggers []TriggerEvent, emit func(db.Activity)) (met bool, reason string, err error) {
	ctx, span := telemetry.Start(ctx, "pojun.plan",
		attribute.Int64("task.id", taskID),
		attribute.String("gen_ai.request.model", p.model),
	)
	defer span.End()
	// cold-digest §2.3/§7: advance this task's planner-round counter, maintain the
	// cold_since_round stamps, and (if a threshold is hit) kick off background
	// compaction. Synchronous part is cheap (a few queries); the LLM compaction
	// runs in a detached goroutine so it never adds latency to this round.
	p.compactor.OnPlannerRound(ctx, ts)
	tsx := NewToolSet(ts, "planner")
	tsx.SetVision(p.vision())
	tsx.SetEgressProxy(p.proxyAddr, p.proxyCACert) // 原生 http_request/session_login 与 Bash 同源出口
	tsx.SetFindingRecorder(p.findingRecorder)
	tsx.SetScopeFlags(p.scopeGuard, p.scopeInheritWrites, p.crossTaskNotifyDedup)
	if p.intentQueue != nil {
		tsx.SetIntentQueueLimit(p.intentQueue)
	}
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetProgramProfile(p.programProfile)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.killWork = p.killWork         // enable kill_work tool (nil = unavailable)
	tsx.steerWork = p.steerWork       // enable steer_work tool (nil = unavailable)
	tsx.consultModel = p.consultModel // enable consult_model tool (nil = unavailable)
	tsx.attributions = p.attributions // Guard 归因 → 概览 guard_attributions 块（nil = 省略）
	if origin, _ := ts.OriginFactID(); origin > 0 {
		tsx.SetOwnerNode(origin) // planner-side anchors default to the task root (origin fact)
	}
	// 领域工具 + 基础默认工具集（Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash）
	// 资产覆盖度功能关闭时剔除 add_task_scope/list_untested_assets（不入 prompt）。
	base := append(tsx.DropCoverageTools(tsx.PlannerTools()), actool.DefaultTools()...)
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts), Kind: KindPlanner})
	ctx = WithToolQuery(ctx, goal)
	tools, def, cleanup := AugmentTools(ctx, "planner", base)
	defer cleanup()
	// 关键态势（刚完成的意图 + 预取的完整图）改放【本轮 user 输入】(见下方 input)，system
	// 只留静态规划正文。move-out 让 system 每轮稳定、更利于缓存；代价是若单轮变长，态势可能
	// 被 compaction 压缩（planner 单轮通常短，风险低）。situational 会拼进下方 input。
	situational := renderTriggers(ts, triggers) + renderGraphOverview(tsx.graphOverviewData())
	// 经验层（v0.4.94）：历史成功先例注入——按任务根域与技术栈匹配 playbook Top3。
	if pb := renderPlaybookPriorities(taskID); pb != "" {
		situational += pb
	}
	// 积压治理（v0.4.68）：把排太久/前提疑似失效的 open 意图摆到本轮输入，要求裁决。
	// 只提示不自动杀——退役要由模型写原因，保留可追溯性。
	situational += renderBacklogHygiene(ts)
	// 任务级 deadline / 终局模式(经 ctx 注入,见 taskclock.go)。终局那一轮把任务超时
	// planner 收尾词作为【本轮操作指令】拼进本轮 user 输入(随 situational),让它只做最后
	// 目标判定、不产新意图。
	tc := taskClockFrom(ctx)
	if tc.Final {
		words := resolveTaskTimeoutWrapup("planner")
		if tc.FinalReason != "" && tc.FinalReason != "timeout" {
			words = AutoFinishWrapup("planner", tc.FinalReason)
		}
		situational += "\n\n【任务终局收尾（本轮特殊指令，覆盖上面的常规规划流程）】：" + words
	}
	// 本任务的工作目录 <workDir>/tasks/<taskID>，先建好。
	taskDir := ensureRunDir(p.workDir, taskID, 0)
	// 共享目录注入：planner 也要能调 job_start/job_status/save_script/run_script/
	// poc_scaffold——漏了这行它们统一报「任务共享目录不可用（runDir 未注入）」
	// （worker 有注入所以从不报错，问题只在规划者/主 Agent 侧复现）。
	tsx.SetRunDir(taskDir)
	ctx = intercept.WithReviewContext(ctx, taskDir, intercept.ReviewBackground{})
	sysBody := plannerSystemWith(goal, p.workDir, taskDir, p.promptOverlay())
	if p.wantConstraints() {
		sysBody += constraintBlock(ts) // 操作约束(若有)注入系统提示,框定探索边界
	}
	sysBody += ProgramProfileBlock(p.programProfile)
	if p.taskAuthBlock != "" {
		sysBody += p.taskAuthBlock // 多角色凭据只暴露 ID/角色/健康状态，不含明文
	}
	// 自主推进：完成优先（目标未达成不得以「边际收益」收场）。
	sysBody += autopilotTail(ctx, autopilotPlannerGuidance)
	// 派发节奏（v0.4.68）：本轮新增上限 + 退役护栏说明。
	if p.intentQueue != nil {
		limit, workers := p.intentQueue()
		active, _ := ts.CountActiveIntents()
		sysBody += pacingPlannerGuidance(limit, workers, active)
	}
	system, boundary := deferredSystem(sysBody, def)
	// planner 无自身墙钟预算;有 deadline 时把 MaxDuration 夹逼到剩余,让在跑的规划轮在
	// 任务到点时进收尾(因超时→任务超时词,因步数→per-run 词)。
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, 0)
	settle := wrapupSettlement("planner", nil)
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("planner", nil, clamped)
	}
	opts := agentcore.Options{
		Provider:        p.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		EnableWebFetch:  true, // 走记录代理留痕；载入代理 CA 验证 MITM 重签的 HTTPS 证书
		WebFetchProxy:   p.proxyAddr,
		WebFetchCACert:  p.proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:       p.webSearch.Enabled,
		WebSearchBackend:      p.webSearch.Backend,
		BraveSearchAPIKey:     p.webSearch.BraveKey,
		TavilySearchAPIKey:    p.webSearch.TavilyKey,
		DeepSeekSearchBaseURL: p.webSearch.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  p.webSearch.DeepSeekAPIKey,
		DeepSeekSearchModel:   p.webSearch.DeepSeekModel,
		WebSearchProxy:        p.webSearch.Proxy,
		BashEnv:               bashChildEnv(p.proxyAddr, p.proxyCACert), // Bash 子命令默认走代理+信任 CA+凭据遮蔽+身份环境
		WorkingDir:            taskDir,                                  // 本任务工作目录 <workDir>/tasks/<taskID>
		ToolOutputDir:         cmdOutDir(taskDir),
		MaxTurns:              p.maxTurns, // 0 = unlimited (configurable in agent management)
		MaxDuration:           maxDur,     // 0=不限;有 deadline 时=距 deadline 剩余
		Compaction:            compactionConfig(p.compactionWindow()),
		// 跨唤醒共享的规划待办：让串行链在多轮之间保留（session 是新的，store 不是）。
		Todos: p.todoFor(ts.ID()),
		// 命中【本轮】步数预算→ SDK 跑收尾:把本轮已想清楚的结论落地(该派的 add_intent、
		// 能证的 prove_goal、串行链记 TodoWrite),而非停止规划——planner 之后仍会被反复唤醒。
		// clamped(被任务 deadline 夹逼)时改用 PromptByReason(见 wrapupSettlementForTask)。
		Settlement:   settle,
		NonStreaming: p.nonStreaming(), // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:    p.maxTokens(),    // 0 = 不发上限,由服务端默认值决定
		// 工具调用可观测：planner 的工具调用此前完全不可观测（journal 里只有心跳），
		// 无法从日志判断「planner 在干活」还是「planner 卡住不动」。纯旁路，不干预。
		Hooks: toolLogSink(KindPlanner),
	}
	if p.tx != nil { // persist raw LLM conversation; one accumulating file per task's planner
		opts.Transcript = p.tx
		opts.SessionID = fmt.Sprintf("exp%d-planner", ts.ID())
	}
	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	noaSession := fmt.Sprintf("exp%d-planner", ts.ID())
	enableNoa(&opts, p.noaEnabledFn, p.workDir, noaSession, noaWarn(noaSession))
	// 态势（刚完成的意图 + 完整图）现在拼进本轮 user 输入（见下方 input）。user 里还有
	// 指令 + 跨唤醒待办（todo 是模型自己的规划便签，可再生，放 user 即可）。
	// 开场白按「本轮有无具体变动」分两种：有变动 → 指向下方【实际变动】块；无变动
	// (心跳定时巡检 / hint / 恢复等) → 别谎称"图发生了变化",转而提示顺带复查在跑意图。
	lead := "刚有具体变动（见下面的【本次触发本轮的实际变动】），据此规划下一步："
	if len(triggers) == 0 {
		lead = "本轮是**定时巡检（心跳到点）/无具体变动信号**的唤醒——图不一定有新变动。顺带复查在跑意图：长时间无进展或跑偏的用 steer_work 纠偏、方向整个错的用 kill_work 止损；再判定目标、决定是否补方向："
		// 心跳/无变动唤醒时,若全图已无任何 open 或 running 意图 → 探索已停摆(没 worker 在跑、
		// 也没排队方向)。明确告知 planner 并强制其本轮补出新方向,别只复查在跑意图后空转一轮。
		// v6.1/v6.2 例外：所有未达成目标都已被 abandon_goal 自主裁决（技术不可达）
		// 或 challenge_goal 反证（缺人类资源）时允许 0 意图。
		if active, err := ts.HasActiveIntent(); err == nil && !active {
			lead = "本轮是**定时巡检（心跳到点）**的唤醒,且当前**已没有任何 open 或 running 的意图**——没有 worker 在跑、也没有排队中的方向,探索已停摆。先看目标行：**若所有未达成目标都已被 abandon_goal 自主裁决（技术不可达）或 challenge_goal 反证（缺人类资源），本轮允许 0 意图**；否则你**必须**在本轮产出一个或多个向目标推进、且与图中既有意图**互不重复**的新意图(不得产出 0 意图);先据下面的态势判定目标是否已达成,未达成则立即补方向："
		}
	}
	// 硬底线在 system 顶部已完整声明（最高优先），user 里只压成一句提醒——
	// 整段重复每轮多烧 ~200 token 且两处措辞会日久漂移（体检 B8）。
	input := lead + situational + "\n\n据上面的态势，判定目标。目标已【真正达成】（已拿到目标成果/已确认目标漏洞）时用 prove_goal 逐个标记。硬底线提醒见 system 顶部：目标未达成且 frontier_open=0 且无 running 意图时，本轮必须产出意图。" +
		renderPlannerTodos(opts.Todos.List())
	// MaxDuration 现在会在墙钟到点打断在跑工具并就地进收尾(在活 ctx 上),单轮卡死不再
	// 绕过收尾,无需外部硬 ctx 兜底。ctx 只承载 pause / kill / shutdown。
	_, _, err = captureRun(ctx, opts, input,
		func(r db.Activity) {
			if emit != nil {
				r.Worker = "planner" // planner activity has no intent_id (it generates them)
				emit(r)
			}
		})
	return tsx.GoalMet, tsx.Reason, err
}
