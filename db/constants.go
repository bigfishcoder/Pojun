package db

// Exploration node kinds (exploration_nodes.kind).
const (
	KindBegin      = "begin"   // DEPRECATED: legacy task root; new tasks seed an origin fact (KindFact + StateOrigin) instead
	KindGoal       = "goal"    // a task objective
	KindIntent     = "intent"  // an exploration direction (planner-generated)
	KindFact       = "fact"    // a worker's exploration result/conclusion (incl. negative results), tied to its intent
	KindFinding    = "finding" // a confirmed vulnerability (report_finding), distinct from a fact
	KindHint       = "hint"
	KindDigest     = "digest"      // a compressed fold of cold intents/facts (cold-digest-spec §1); lossless — members kept, restorable by id
	KindAttackNode = "attack_node" // 攻击树节点：一条带 AND/OR 前置、tier 定价与 ROI 的作战假设
	KindPrimitive  = "primitive"   // 能力原语：可组合进多跳杀链的弹药（凭据/Token/SSRF/LFI/逆向规范/OAST 回调…）
	// KindTechnique（v6.1 方法层）：可迁移的技术手法——适用条件 + 步骤 + 载荷模板 +
	// 成功信号。与 playbook 的区别：playbook 是某目标的完整攻击链，technique 是
	// 跨目标可复用的单步方法（如 jwt-alg-none、actuator-heapdump）。
	KindTechnique = "technique"
)

// 攻击树节点状态（kind='attack_node'）。语义：
//
//	proposed —— 已提出假设，尚未投入执行资源；
//	active   —— 正在推进（至少一个 targets 意图在跑）；
//	achieved —— 已用证据节点证明达成；
//	failed   —— 假设被证伪（kill_criteria 命中），方向作废；
//	parked   —— 缺前置条件（missing_prereq），等待某条情报解锁后重开；
//	pruned   —— 主动剪枝（ROI 过低 / 被更高价值路径取代），不再投入。
const (
	StateAttackProposed = "proposed"
	StateAttackActive   = "active"
	StateAttackAchieved = "achieved"
	StateAttackFailed   = "failed"
	StateAttackParked   = "parked"
	StateAttackPruned   = "pruned"
)

// 能力原语状态（kind='primitive'）。
const (
	StatePrimitiveAvailable   = "available"   // 可用、未被消费
	StatePrimitiveConsumed    = "consumed"    // 已用于产出（例如凭据已登录成功并派生新意图）
	StatePrimitiveInvalidated = "invalidated" // 已失效（凭据过期 / 入口关闭）
)

// Digest node states (kind='digest'). A digest is 'active' while it renders in
// graph_overview; major compaction retires a merged-away segment to 'superseded'
// (its covers edges repointed to the new digest) — cold-digest-spec §5.1.
const (
	StateDigestActive     = "active"
	StateDigestSuperseded = "superseded"
)

// StateOrigin marks the task root fact (KindFact) seeded at task creation — the
// exploration graph's origin. Every intent traces back to it, so "an intent must
// connect to a fact" holds uniformly from the very first intent. Worker-produced
// facts use state 'confirmed', so this never collides.
const StateOrigin = "origin"

// StateIntentDeleted marks an intent the user假删除(soft delete): it drops out of
// the frontier and graph_overview like other terminal states, but keeps its node
// and full lineage. The delete reason lives in exploration_nodes.delete_reason.
const StateIntentDeleted = "deleted"

// Exploration edge relations (exploration_edges.rel).
const (
	RelSpawns      = "spawns"
	RelDerivedFrom = "derived_from"
	RelYields      = "yields"
	RelProves      = "proves"
	RelCovers      = "covers" // digest --covers--> member (cold-digest-spec §1); source of truth for "which digest folds node X"
	// 作战层边（v5）：
	RelTargets    = "targets"    // attack_node --targets--> intent（该意图服务于这条攻击树假设）
	RelEnables    = "enables"    // primitive --enables--> attack_node / attack_node --enables--> attack_node（解锁下一跳）
	RelAmmunition = "ammunition" // fact/finding --ammunition--> primitive（这条素材构成了该原语）
	RelRefutes    = "refutes"    // fact/intent --refutes--> attack_node（反证：这条攻击树假设被证伪）
	// RelChallenges（v6.1 目标反证）：fact/finding/attack_node --challenges--> goal
	// （这条证据构成对目标定义的反证，交给人类裁决）。
	RelChallenges = "challenges"
)
