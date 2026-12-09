# 破军 Pojun Planner 高级黑帽作战思维改造设计方案（v5 · 军火库全打通最终版）

> **核心定位**：只基于**仓库主干代码**构建，默认黑帽全自主（无回退双轨）。
> 在 v4「OODA+、持久化攻击树、技术栈战役画像、原语合成与二阶 OAST、反推 `reverse_spec`、法医级归因、信任拓扑、全局证伪账本与僵局反刍」基础上，彻底拆除最后 **3 颗底座炸弹**，打通“思考 → 调度 → 武器 → 驻留”全链路：
> 1. **拆除 `intercept` 对后渗透与驻留的错杀**：调整 `intercept/prompt.go` 与 `db/intercept_builtin_rules.go`，放行后渗透打穿、凭据获取、代理隧道与持久化驻留操作，仅保留 `D7` 反蜜罐防线（防止本地被目标递回脚本接管）；
> 2. **黑板 4.5KB 硬配额与动态优先级裁剪**：为 8 个高密作战块设定精确字符预算配额，按 `告警/阻断 > 跳板/原语链 > 攻击树/画像 > 拓扑/证伪` 动态裁剪，杜绝前块挤爆后块；
> 3. **打通主干自带红队军火库台账**：把主干已有的 **WebShell 会话台账（`webshell_*`）、原生 C2（`c2_*`）、持久化台账（`persistence_*`）、OAST（`oast_*`）、白盒/JS 逆向四件套（`js_audit / repo_map / code_trace`）**全部纳入 Planner 态势视野，让指挥官看得见自己手里的活跳板与武器。

---

## 一、主干核心痛点与顶级黑帽能力闭环

| 维度 | 当前主干代码局限 | v5 最终版方案 |
|---|---|---|
| **角色心智与边界** | `plannerDefaultTmpl`、`goalsDefaultTmpl`、`ops_tails.go`、`verification_depth.go` 充斥「授权/SRC/最小范围」自缚约束，`scopeGuardError` 拦截跨界扩面 | 彻底切换为全自主黑帽指挥官心智；`task_scope` 退化为作战种子与覆盖分母，关联旁站/C段/SAN域名/云存储/内网自由扩散与打击（仅保留 `task_constraints` 显式 `deny`） |
| **拦截裁判底座** | `intercept/prompt.go` 的 `D1-D6` 与 `db/intercept_builtin_rules.go` 把改配置、建账号、落持久化、删改数据判 `DENY` | 重构 `intercept/prompt.go` 与规则分类：保留 `D7`（蜜罐反制防线，防本地被目标接管）及用户显式配置的硬规则，其余后渗透/持久化/数据提取/立足控制统一放行 |
| **战略图谱与记忆** | 跨唤醒只有 `TodoStore` 与扁平 `intent` 列表，缺持久化攻击树、原语与全局证伪记忆 | 新增 `KindAttackNode`（`AND/OR` 门、`tier`、`surface`、`ROI`、`missing_prereq`、六态）与 `KindPrimitive`（`cred/token/ssrf/lfi/foothold/oast_callback/stored_sink/reverse_spec/waf_bypass`） |
| **看图打点与跳板视野** | `graphOverviewData()` 只给 `host_count` 与摘要窗口，**看不见拓扑关系、战法画像，也看不见已拿到的 WebShell / C2 Beacon / Persistence 台账** | 黑板置顶注入 `active_footholds`（活跃 WebShell/C2 会话/持久化 ID）、`trust_topology`（同 IP 旁站簇、同指纹簇、Auth 交叉对照）与 `archetype_playbook`（K8s/SPA/Java/PHP/AD 专属杀链） |
| **原语组合与二阶/逆向** | `chain.go` 仅在 `high/critical finding` 触发单跳；`oast_*` 与 `js_audit/repo_map/code_trace` 未进战略推理 | 内置 **Primitive Chainer** 自动合成多跳链（`InfoLeak+Auth`、`LFI+Config`、`SSRF+Metadata`、`oast_callback+stored_sink` 二阶盲打、`reverse_spec+隐藏API`） |
| **失败归因与防灌水** | 仅看 `guard_attributions` 数字与 `lesson` 文本，水意图与无差异重派频繁空转 | `engine_reflection.go` 接入**法医级失败归因分类器**；`addOneIntent` 落地三道硬闸（空洞拦截、证伪/同矢量重派拦截、ROI×Tier Go 侧定权） |
| **黑板防挤爆与破壁收官** | 信息一多互相截断；连续停滞时直接建议 `goal_met` 收尾 | **硬配额分层裁剪器（≤4.5KB）**保底关键信号不丢；停滞时触发 **Synthesis Round（僵局反刍轮）** 强迫回溯冷区与流量重关联 |

---

## 二、总体架构（四层战略引擎 + 底座打通）

```text
┌──────────────────────────────────────────────────────────────────────────────┐
│ 1. 确定性战略感知与法医诊断层（纯 Go 预计算，黑板 Index ≤4.5KB 分区硬配额）       │
│ ┌─────────────────┐ ┌─────────────────┐ ┌─────────────────┐ ┌──────────────┐ │
│ │ 活跳板与拓扑网   │ │ 战役画像引擎     │ │ 法医级归因分类器 │ │ 原语与证伪网 │ │
│ │ ·WebShell/C2台账│ │ ·K8s/SPA/Java   │ │ ·DNS/TLS/WAF/   │ │ ·Chainer合成 │ │
│ │ ·同IP/C段旁站簇  │ │  PHP/AD 画像识别 │ │  Auth/Rate/过滤 │ │ ·二阶OAST链  │ │
│ │ ·Auth凭据交叉面  │ │ ·专属高胜率打法 │ │ ·假200/蜜罐告警 │ │ ·reverse_spec│ │
│ │ ·管理/数据面分级 │ │ ·动态OPSEC节奏  │ │ ·架构级绕过建议 │ │ ·Refuted账本 │ │
│ └─────────────────┘ └─────────────────┘ └─────────────────┘ └──────────────┘ │
└──────────────────────────────────────┬───────────────────────────────────────┘
                                       ▼
┌──────────────────────────────────────────────────────────────────────────────┐
│ 2. 持久化战略图谱层（db/constants.go, schema.sql, exploration.go）             │
│ · KindAttackNode：proposed → active → achieved / failed / parked / pruned    │
│ · KindPrimitive ：cred / token / ssrf / lfi / foothold / internal_net /      │
│                   reverse_spec / oast_callback / stored_sink / waf_bypass    │
│ · 关系边：targets / requires / enables / ammunition / refutes                │
└──────────────────────────────────────┬───────────────────────────────────────┘
                                       ▼
┌──────────────────────────────────────────────────────────────────────────────┐
│ 3. 指挥官大脑、质量闸门与拦截底座（agent/* + intercept/prompt.go）             │
│ · 心智重塑：OODA+ 七步推演、协议/代码逆向反推、状态机/并发推理、立足黄金 5 动作  │
│ · 硬质量闸门：addOneIntent 校验假设/判据/防重/Refuted解锁 + Go 侧 ROI×Tier定权  │
│ · 底座对齐：放开 Scope 扩散；intercept 保留 D7 防蜜罐反制，放行后渗透与驻留    │
└──────────────────────────────────────┬───────────────────────────────────────┘
                                       ▼
┌──────────────────────────────────────────────────────────────────────────────┐
│ 4. 全谱系事件总线与破壁调度（agent/chain.go, server/engine.go）                │
│ · 弹药/原语/WebShell/C2/OAST/逆向还原即时唤醒 + 自动解锁 parked 攻击树分支      │
│ · 僵局综合反刍轮（Synthesis Round）：强制回溯冷区摘要与历史流量重关联            │
└──────────────────────────────────────────────────────────────────────────────┘
```

---

## 三、核心模块详细设计

### 模块 1：持久化攻击树、原语节点与全局证伪账本（Data Layer）

- **改动文件**：`db/constants.go`、`db/schema.sql`、`db/exploration.go`
- **具体设计**：
  1. **新增探索节点类型**（`db/constants.go`）：
     - `KindAttackNode = "attack_node"`：状态 `proposed | active | achieved | failed | parked | pruned`；Payload 含 `title, tier(crown|core|outer), surface(management|data|internal|external), logic(AND|OR), parent_id, hypothesis, success_criteria, kill_criteria, roi, evidence_ids, missing_prereq, parked_reason`。
     - `KindPrimitive = "primitive"`：状态 `available | consumed | invalidated`；Payload 含 `ptype, target, summary, detail, source_node_id, spec`（供 `reverse_spec` 存接口路径/签名算法/参数模板，或 `oast_callback` 存 `oast_token` 与投放点）。
  2. **新增边关系**：
     - `RelTargets = "targets"`（`attack_node -> intent`）
     - `RelEnables = "enables"`（`primitive -> attack_node` / `attack_node -> attack_node`）
     - `RelAmmunition = "ammunition"`（`fact/finding -> primitive`）
     - `RelRefutes = "refutes"`（`fact/intent -> attack_node`）
  3. **数据库约束幂等升级**（`db/schema.sql`）与辅助操作（`db/exploration.go`）：
     - 幂等扩展 `ck_node_kind`、`ck_node_state`、`ck_edge_rel`；
     - 新增 `SetNodeStateAndReason`、`MergeNodePayload`、`ListByKinds`。

---

### 模块 2：纯 Go 黑帽战略推理内核（`agent/blackhat_strategy.go`）

1. **活跳板与驻留台账采集（Active Footholds）**：
   - 在 `graphOverviewData()` 汇总当前任务的活跃跳板（只读查询主干现有台账）：
     - 存活 WebShell（`webshells` 表或 `webshell.Default().List`）、原生 C2 已审批上线会话（`nativeC2.C2ListSessions`）、已登记持久化机制（`persistence.Default().List`）；
     - 向黑板直接输出紧凑台账（如 `Footholds: WebShell#3(10.0.1.5 php www-data) | C2#2(WIN-DC01 SYSTEM) | Persist#1(cron)`），避免 Planner 重复攻打已控制的节点，并可直接下发横向/内网穿透意图。
2. **资产-信任-鉴权拓扑聚合器（Trust & Auth Topology）**：
   - 聚合 `assets` 表现有字段：
     - **共享基础设施簇**：按 `IP` / `CSegment` 聚合同机旁站与多端口服务；按 `FaviconMMH3` / `Technologies` 聚合同指纹产品族；
     - **信任与凭据交叉面**：汇总带 `Auth` 的资产及 `KindPrimitive(cred/token)`，对比无凭据同域/同指纹后台，直接标出**可喷射/复用的高概率目标**；
     - **攻击面分层提取**：识别管理面（`admin/mgr/console/actuator/swagger/graphql/oauth/sso`）与数据/基础设施端口（`22/445/3306/6379/9200/2375`）。
3. **技术栈战役画像引擎（Archetype Playbook Selector）**：
   - 自动匹配 `Technologies` + `OpenPorts` + URL 特征，判定主导作战原型并输出高胜率打法树建议：
     - `cloud_native_k8s`、`modern_spa_api`、`legacy_java_enterprise`、`php_cms_edge`、`ad_intranet`。
4. **原语合成与二阶盲打引擎（Primitive Chainer + Second-Order OAST + `reverse_spec`）**：
   - 自动扫描 `primitive` / `fact` / `finding`，输出多跳组合链（`InfoLeak+AuthBypass`、`LFI+Config`、`SSRF+Metadata/Internal`、`WeakCred+同簇管理面`、`Foothold+内网路由`、`WAF_Block+找真实源站`）；
   - **二阶/异步盲打链**：`stored_sink` + `oast_callback` 自动生成「投放 OAST 盲打载荷 → 触发异步/管理面 → `oast_poll` 收割」链式建议；
   - **逆向直驱链**：存在 `reverse_spec`（`js_audit`/`repo_map`/`code_trace` 还原的隐藏接口、密钥或签名规则）时置顶生成「灰盒精确打击」建议。
5. **法医级失败归因分类器（Forensic Blocker Classifier）**：
   - 归类为 `dns_fail` / `tls_net_reset` / `waf_block` / `rate_limit` / `auth_reject` / `input_filtered` / `honey_or_soft_block`；
   - 输出匹配根因的**架构级绕过菜单**（如 `waf_block` 优先查真实源站 IP、HTTP 走私/解析歧义、备用老接口）。
6. **假 200 / 蜜罐感知 & OPSEC 动态评估**：
   - 识别多路径相同 `ContentLength` 的假 200（软 404/欺骗页）及诱饵脚本/假 flag 特征，打标 `anomaly_signal: soft_200 | honeypot_bait`，动态将 OPSEC 从 `loud` 降噪至 `low-noise`/`evasive`。
7. **全局证伪账本（Refuted Ledger）& ROI×Tier 算分**：
   - 按 `(asset_id, dimension)` 聚合已证伪历史；
   - `ROI = clamp((Impact*0.4 + Probability*0.3) / (1 + Cost*0.2 + Risk*0.1), 0, 10)` × `TierWeight(crown=1.0 / core=0.7 / outer=0.4)`。

---

### 模块 3：Planner 工具链、黑板硬配额投影与质量硬闸门

**改动文件**：`agent/tools.go`、`agent/toolcatalog.go`、`agent/blackboard.go`

1. **新增两个战略工具**（注册进 `PlannerTools()` 与 `BuiltinToolSeeds()`；`register_primitive` 同步绑给 `WorkerTools()`）：
   - `manage_attack_tree`：`create / update / transition / prune / park / reopen`，强校验 `active`/`achieved` 必须挂证据 ID、`parked` 必须写 `missing_prereq`、禁止成环。
   - `register_primitive`：沉淀 `cred / token / ssrf / lfi / upload / infoleak / foothold / internal_net / reverse_spec / oast_callback / stored_sink / waf_bypass`。
2. **升级 `add_intent` 与 `addOneIntent` 三道实战硬闸门**：
   - 扩展 `intentItem`：`attack_node_id`、`role(recon|reverse|exploit|bypass|postex|collection)`、`tier`、`opsec`、`kill_criteria`、`bypass_vector`、`new_evidence_id`、`impact/probability/cost/risk`。
   - **闸门 1（防空洞废单）**：非纯开局侦察意图，必带 `hypothesis` 与 `kill_criteria`（或关联 `attack_node_id` 继承），否则拒收；
   - **闸门 2（法医与证伪拦截）**：`(asset_id, dimension)` 在 `Refuted Ledger` 或最近 3 条 `forensic_blockers` 中刚失败过，且无 `bypass_vector` 也无 `new_evidence_id`/`reverse_spec`，直接打回并回显法医根因；
   - **闸门 3（Go 侧 ROI 定权）**：传入四维因子或 `attack_node_id` 时，服务端算分并覆写 `priority`（1–10）。
3. **解除 Scope 写入阻断（Seed 自由扩散）**：
   - 修改 `addOneIntent`（`:1517-1530`）与 `scopeGuardError`（`:2436-2494`）：默认放行种子扩散出的关联域、旁站、C 段、内网主机、云存储；仅对显式 `task_constraints(deny)` 拦截。
4. **黑板 Index 分区硬配额设计（`blackboard.go`，总上限 `4500` 字节，绝不互相挤爆）**：
   将 Index 拆为固定配额的优先级槽位，确保后段高优告警永不被前段挤掉：
   - **P0（保底永不裁剪，≤1400B）**：目标进度 + 规模 + `escalation_alerts`（超时阶梯） + `forensic_blockers`（法医根因+绕过+蜜罐告警） + `active_footholds`（活 WebShell/C2/Persist）；
   - **P1（核心战略槽，≤1500B）**：`primitive_chains`（含二阶 OAST 与 `reverse_spec`） + `ammunition_pool` + `attack_tree_brief`；
   - **P2（态势参考槽，≤1000B）**：`archetype_playbook` + `trust_topology` + `refuted_ledger`；
   - **P3（弹性尾槽，≤600B）**：`hints` / `recent_lessons` / `recent_facts` / `finding_list`（余量不足时先折叠 P3 至 `summary` 视图）。

---

### 模块 4：拦截底座对齐与认知提示词彻底黑帽化

**改动文件**：`intercept/prompt.go`、`db/intercept_builtin_rules.go`、`agent/planner.go`、`agent/goals.go`、`agent/ops_tails.go`、`agent/verification_depth.go`、`agent/constraints.go`、`agent/autopilot.go`、`agent/worker.go`

1. **底座对齐：`intercept/prompt.go` & `db/intercept_builtin_rules.go`**：
   - 改造 `DefaultJudgePrompt`：移除阻碍实战的 `D1–D6`（不再拦截后渗透配置修改、账号权限接管、持久化写入、凭据导出或业务数据提取）；
   - **完整保留 `D7`（蜜罐反制防线）**：继续严防在本地平台主机执行目标递回脚本/恶意包（如 `curl | bash`、反序列化目标文件、`git checkout` 目标恶意 hooks），保护操作机本身安全；
   - 对齐 `db/intercept_builtin_rules.go`：将涉及后渗透/持久化的常规工具/命令从硬 `deny` 调整为放行或仅保留极端不可逆本机自毁防护。
2. **`goals.go`**：废除「侦察不是目标」「最小范围原则」，改为从种子扩散到核心控制/数据获取的战役级阶段目标拆解。
3. **`planner.go`（`plannerDefaultTmpl`）**：
   - 保留主干抗空转机制（空队列硬底线、复读闸门、`exhausted` 区分、接续代数上限、`TodoWrite` 串行链）；
   - 植入顶级黑帽思维协议：**OODA+ 五层推演**、**低危原语串联**、**JS/源码逆向转灰盒（`reverse_spec`）**、**二阶异步与 OAST 盲打**、**业务状态机/并发竞态推演**、**防御者架构建模与源站绕过**、**立足后黄金 5 动作（地形→收割凭据→稳固 WebShell/C2/持久化→内网横向→核心数据定位）**、**每轮蓝队对抗三自问**。
4. **`ops_tails.go` & `verification_depth.go` & `constraints.go` & `autopilot.go`**：
   - 删除 `scopeVerifyPlannerGuidance` 的双域复核阻断；
   - 重塑 `engagementFraming` 与 `impactOrchestrationGuidance`：清除「第一方授权/SRC 验收/非破坏禁止持久化」限制，保留「产出卫生」（防 PoC 泄露平台指纹）；
   - `autopilot.go`：禁止以「边际收益低/信息不足」退缩收场。
5. **`worker.go`（协同对齐）**：
   - 解除「最小验证即止」限制，按 `hypothesis / success_criteria / kill_criteria / opsec` 深入执行；
   - 明确要求把逆向成果调用 `register_primitive(ptype="reverse_spec")` 写回，OAST 投放点写 `stored_sink`/`oast_callback`，失败时写清已试绕过维度，并善用 `webshell_*` / `c2_*` / `persistence_*` 巩固战果。

---

### 模块 5：全谱系触发、法医记录与僵局反刍轮（Engine Layer）

**改动文件**：`server/engine_reflection.go`、`agent/chain.go`、`server/engine.go`、`server/depth_nudge.go`、`server/autopilot_extend.go`

1. **`server/engine_reflection.go`**：在 `recordIntentReflection` 中执行法医分类扫描，将 `blocker_class`、`blocker_signature`、`anomaly_signal`、`tried_vectors` 写入 `intent_reflections.payload`。
2. **`agent/chain.go` & `server/engine.go`**：
   - 扩展触发总线：除 `report_finding` 外，`record_fact` / `register_primitive` / `insert_assets` 写入凭据、`reverse_spec`、`oast_callback`、`foothold`、同 IP 旁站或拦截特征时即时产生带摘要的 `TriggerEvent` 唤醒 Planner；
   - **Auto-Unlock Parked**：新增原语或凭据时自动扫描 `parked` 节点，若 `missing_prereq` 被命中则注入 `reopen_parked` 唤醒提示；
   - **僵局综合反刍轮（Synthesis Round）**：停滞且目标未达时**不建议 `goal_met`**，先发 `synthesis_wakeup` 强制 Planner 调用 `expand_digest` / `list_facts` / `traffic_search` 回顾早期折叠线索、尝试二次原语组合与逆向反推，确认彻底穷尽后才允许收官。

---

## 四、精准改动文件清单

| 阶段 | 文件路径 | 核心改动 |
|---|---|---|
| **1. 图谱数据层** | `db/constants.go` | 新增 `KindAttackNode`、`KindPrimitive`、`StateAttack*`、`StatePrimitive*`、`RelTargets`/`RelEnables`/`RelAmmunition`/`RelRefutes` |
| | `db/schema.sql` | 幂等扩展 `ck_node_kind`、`ck_node_state`、`ck_edge_rel` |
| | `db/exploration.go` | 增加 `SetNodeStateAndReason`、`MergeNodePayload`、`ListByKinds` |
| **2. 战略推理内核** | `agent/blackhat_strategy.go`（新建） | 攻击树校验；ROI×Tier 算分；**活跳板台账汇聚**；资产-信任拓扑聚合；**技术栈战役画像**；**Primitive Chainer（含二阶 OAST & `reverse_spec`）**；**法医归因分类器 & 架构绕过树**；**假 200/蜜罐 & 动态 OPSEC**；**全局证伪账本** |
| | `agent/blackhat_strategy_test.go`（新建） | 全模块单测（画像匹配、原语/二阶链合成、法医分类、证伪账本、拓扑聚类、ROI 排序、攻击树校验、配额裁剪） |
| **3. 工具与黑板** | `agent/tools.go` | 注册 `manage_attack_tree`、`register_primitive`；升级 `addOneIntent`（三道质量闸门 + Go 侧 ROI 定权 + 解除 Scope 拦截）；改写 `scopeGuardError`；升级 `graphOverviewData()`（含活跳板/拓扑/法医/原语） |
| | `agent/toolcatalog.go` | 新工具录入 `BuiltinToolSeeds()` |
| | `agent/blackboard.go` | 实施 **P0–P3 分区硬配额（≤4.5KB）**，确保关键信号永不被挤出视野 |
| **4. 拦截底座与心智** | `intercept/prompt.go`、`db/intercept_builtin_rules.go` | 放行后渗透与驻留动作，保留 `D7` 防蜜罐反制 |
| | `agent/goals.go`、`agent/planner.go` | 重写 `goalsDefaultTmpl` / `goalsScopeTail` / `plannerDefaultTmpl` |
| | `agent/ops_tails.go`、`agent/verification_depth.go` | 删除边界阻断；重构交战框架与纵深编排尾巴（留产出卫生） |
| | `agent/constraints.go`、`agent/autopilot.go`、`agent/worker.go` | 消除保守边界限制；对齐 Worker 原语/逆向/二阶回写、跳板巩固与深入执行 |
| **5. 引擎与法医闭环** | `server/engine_reflection.go` | 终态法医分类器落库 `intent_reflections.payload` |
| | `agent/chain.go`、`server/engine.go`、`server/depth_nudge.go`、`server/autopilot_extend.go` | 全谱系事件唤醒、`parked` 自动解锁、时间阶梯与 `Synthesis Round` 僵局反刍触发 |

---

## 五、验收与测试标准

1. **构建与纯 Go 单测**：`go build ./...` 与 `go test ./agent/... ./intercept/... -run "TestBlackhat|TestPrompt|TestToolCatalog|TestBlackboard|TestDefaultJudge" -count=1` 全绿。
2. **PostgreSQL 集成测试**：按 `AGENTS.md` 启动 `postgres:16-alpine` 新鲜库执行 `POJUN_PG_DSN=... go test -p 1 ./db/... ./agent/... ./server/... ./intercept/... -count=1`。
3. **顶级黑帽实战 7 项硬指标验收**：
   - 跳板感知：已有 WebShell / C2 / Persistence 时，黑板 `active_footholds` 置顶显示，Planner 直接派生内网横向与凭据收割，不重复打入口；
   - 拦截放行：后渗透配置改动与驻留脚本不再被 `intercept` `D1–D6` 误杀，同时 `D7` 蜜罐反制防线有效；
   - 画像与拓扑：识别 K8s/SPA/Java/PHP/AD 后即时输出对应打法树，同 IP 旁站与 `Auth` 交叉面自动触发复用；
   - 原语与二阶/逆向：`InfoLeak/LFI/SSRF` 自动合成多跳；`stored_sink + oast_callback` 串联异步盲打；`reverse_spec` 直驱灰盒绝杀；
   - 法医级换路与证伪拦截：触发 `waf_block` 后无 `bypass_vector` 或新证据的同维度重派被 `add_intent` 硬拦截；
   - 黑板防挤爆与僵局反刍：P0 告警与跳板台账在海量节点下仍完整可见；停滞时触发 `Synthesis Round` 回溯冷区与流量重关联。
