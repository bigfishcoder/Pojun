package db

import (
	"errors"
	"fmt"
)

// 内置任务模板（v0.4.60，PentestAgent Playbook 思路）：把实战验证过的入侵链
// （入口→打点→拿权限→取数→横向）做成预置 Playbook，建任务时一键套用。
//
// 种子策略与拦截规则同款：settings flag 记批次，插过即跳过；用户后续的删除/修改
// 不被复活。v6 批次例外：按 nkey 覆盖刷新文案（见 task_playbook_seed_v6.go）。

type builtinTaskPlaybook struct {
	name        string
	description string
	goal        string
}

var builtinTaskPlaybooks = []builtinTaskPlaybook{
	{
		name:        "Playbook：Web 站点拿站全流程（资产→打点→GetShell）",
		description: "适用：单个或少量 Web 目标的完整入侵链。流程：资产与真实 IP→指纹与暴露面→未授权/组件漏洞→上传或 SQLi 打点→落马→提权→内网立足点。每一步有可判定的成功标准，不通过不跳步。",
		goal: `对「{{目标名称}}」完成从外部入口到服务器权限的完整拿站，目标是 webshell 落地并确认可执行命令。

【作战流程（串行，前一步没拿到事实不进下一步）】
1. 资产与真实 IP：DNS/子域/证书透明度/历史解析/MX/非标准端口；先判断是否在 CDN 后面——http_probe 直连对比响应头、证书、404 页面，找源站 IP。资产全部 insert_assets。
2. 指纹与暴露面：中间件/框架/CMS 版本、目录与接口、前端 JS 里的接口与密钥（SPA 必跑 js_audit 查 sourcemap）。重点扫 .git/.env/备份/Swagger/Actuator/phpinfo/目录遍历/源码泄露。
3. 打点，按性价比排序：
   - 上传点：头像/证件/附件/导入/二维码，测后缀（phtml/php5/pht/phar）、MIME、内容头、二次渲染、Apache 多后缀；成功后 webshell_generate 生成马体，投递并 webshell_save 登记。
   - SQLi：报错/布尔/时间盲注，先 count 再抽样，不直接拖全库。
   - 未授权与越权：/api/ /admin/ /manage/ /internal/ 批量测无 token；session_login 建 A/B 双身份跑越权矩阵。
   - 组件 RCE：先指纹再行为验证，scan_with_nuclei 筛完手工确认，不拿版本号当 RCE。
4. 落马与确认：webshell_probe 确认存活（sentinel_ok=false 就查 raw_head，别当成功），webshell_exec 执行 id/whoami/hostname/uname -a 记录用户、权限、发行版、可写目录。
5. 提权：Linux 走 sudo -l / SUID / 定时任务 / 内核与组件 CVE；Windows 走 whoami /priv、未引号路径、存储凭据。拿到 root/SYSTEM 才算提权成功。
6. 立足点：pivot_recon 解析 ip addr / route / arp / ss 的输出，得到内网可达段、监听端口、已建连对端，为横向准备。
7. 归档：每个入口、每个失败方向、每个凭据都 record_fact；shell 位置与权限写清楚，方便下次直接接上。

【操作纪律】
不 rm / dd / shutdown；不写业务数据；拖库先 count 后抽样；WAF 全拦就换入口，不硬打。
webshell_exec 的命令与输出只进审计，对话里用「WebShell#id」指代。`,
	},
	{
		name:        "Playbook：内网域渗透（立足点→提权→凭据→域控）",
		description: "适用：已有边界 shell 或 VPN/办公网可达。流程：立足点稳定化→本机提权→凭据收集→横向→域内专项（Kerberoast/DCSync/ADCS）→拿到域管理权限。",
		goal: `以「{{内网网段/跳板}}」为起点完成域内推进，目标是拿到域管理员或等价权限。

【作战流程】
1. 立足点稳定化：身份/权限/网络位置/防御面（EDR/杀软/出网限制）；落初始访问 fact。先确认出网与横向通道，别急着打。
2. 本机提权：Linux 走 sudo -l/SUID/定时任务/服务配置/内核 CVE；Windows 走 whoami /priv/未引号路径/存储凭据/令牌窃取；search_vulns 查内核与组件提权。
3. 凭据收集：配置文件/SSH 私钥/历史命令/LSASS/SAM/DPAPI/GPP/浏览器保存的密码——凭据全文写 fact，逐组验证可用性，不猜。
4. 横向移动：凭据直连 SSH/RDP/SMB/WinRM → impacket 族（psexec/wmiexec/secretsdump）→ 隧道（chisel/ligolo）→ 只扫已证明可达的段。
5. 域内专项：域枚举 → Kerberoast/AS-REP → 委派 → ADCS（certipy find -vulnerable）→ DCSync（拿到权限后导 krbtgt 哈希，最小集）。
6. 拿域控：优先 DCSync 拿 krbtgt + 域管哈希；备选 zerologon / ADCS ESC1-8 / 委派链。拿到后只读验证一条域管命令，不铺开。
7. 汇总：核心资产（数据库/代码仓库/CI/财务系统）清单 + 每个节点的凭据来源 + 可达下一跳，report_finding 画路径图。

【操作纪律】
域控与生产主机不做写操作；密码喷洒先查锁定策略、每账号最多 2-3 次；持久化只验证可行性不实际部署；被 EDR 拦就记录形态换手法，不反复硬打。`,
	},
	{
		name:        "Playbook：APP 逆向 + 后端 API 打穿",
		description: "适用：目标移动 APP（APK/IPA）及其后端。流程：脱壳反编译→提取接口/密钥/签名→抓包补全→API 越权与注入→批量取数。逆向是为了拿钥匙，主战场在服务端。",
		goal: `对「{{APP 名称与后端 API}}」完成客户端逆向与后端打穿，目标是拿到可批量调用的接口权限或用户数据。

【作战流程】
1. 脱壳与反编译：APK 先查壳（frida-dexdump / 黑DEX 脱壳），再 apktool/jadx 反编译；IPA 走 class-dump/Hopper。提取全部接口、baseURL、签名算法、硬编码 AK/SK/token（全文落 fact）、导出组件与 deep-link。
2. 动态补全：挂代理抓包（SSL 校验只对自有包做绕过）→ 核对静态接口与真实流量差异；Frida hook 关键函数拿明文参数与密钥。
3. API 打穿：用还原的签名算法直接调后端 → 越权（换 id/换 token/去掉鉴权头）/未授权/注入/逻辑漏洞 → 每条最小样本留证。
4. 客户端面：导出组件启动参数注入、WebView 注入、allowBackup 导出、证书校验缺失；能打通到服务端数据的优先。
5. 批量与归档：确认越权后先抽样验证，再决定是否批量；接口清单 insert_assets(type=endpoint)，凭据与密钥 record_fact。

【操作纪律】
不碰与目标无关的 APP；涉及用户隐私的接口先证明一条可读，批量前先看目标负载。`,
	},
	{
		name:        "Playbook：目标测绘与软柿子挑选（批量资产→打分→打点顺序）",
		description: "适用：手里有一批域名/IP，要先决定打谁。流程：归属核实→子域与端口→指纹与暴露面打分→排出前三优先目标。本阶段只测绘不利用，产出的是打点顺序。",
		goal: `对「{{目标域名/IP 范围}}」完成测绘与选型，产出一份按性价比排序的打点清单。

【作战流程】
1. 归属核实：备案/证书/whois/ASN，逐条记录归属证据，避免打错人。
2. 资产发现：被动子域优先，再端口与服务识别、HTTP 指纹；http_probe 批量探活，全部 insert_assets。
3. 暴露面打分：管理后台暴露、调试端点（Swagger/Actuator/Druid）、过期组件、默认页、匿名可访问服务、上传入口、老版本 CMS——每项给「利用难度 × 收益」评分。
4. 排序：按评分排出前三个优先目标，写清每个目标的入口、疑似漏洞类型、建议手法。
5. 归档：资产清单（域名/IP/端口/服务/指纹）+ 打分表 + 打点顺序，record_fact 落库。

【操作纪律】
本阶段只做存在性与指纹确认，不爆破、不目录暴破——省时间也少留痕；下一阶段按本清单直接打。`,
	},
}

// v0.4.99：第二批内置 Playbook。独立 flag，老库 task_playbooks_v1=done 不会
// 让本批永久不可见（这是第一批 seed 设计的已知迁移坑）。
var builtinTaskPlaybooksV2 = []builtinTaskPlaybook{
	{
		name:        "Playbook：微信小程序逆向（包→接口→越权→云开发打穿）",
		description: "适用：拿到 wxapkg/zip 或小程序 AppID。流程：解包→提取接口/密钥/云环境→登录态与越权矩阵→云开发与支付打穿→批量取数。包是入口，后端才是主战场。",
		goal: `对「{{小程序名称/AppID}}」完成小程序逆向与后端打穿，目标是拿到接口权限或云开发资源。

【作战流程】
1. 输入与资产：定位 uploads 下的 .wxapkg/.zip/目录，提取 AppID（wx+16 hex，不要用 wxid）；insert_assets(type=app, bundle_id=<AppID>, app_name=<名称>)。
2. 解包：加载 Skill("mini-program")，执行 ${SKILL_DIR}/scripts/miniapp_unpack.sh --in <包> --out <taskRoot>/miniapp --appid <AppID>；source/ 取质量分最高者，manifest.json 记录包哈希/工具/质量分。partial 时以动态验证补齐。
3. 静态挖料：miniapp_audit(dir=<taskRoot>/miniapp/<AppID>/source, appid=<AppID>)；endpoints 批量 insert_assets(type=endpoint)，secrets 全文 record_fact，云 env/函数/集合单独记录。
4. 路由与高价值页面：读 app.json/app-config.json，列出主包/分包/插件页面；标记登录/支付/订单/地址/会员/上传。
5. 动态打穿：
   - 抓包：按 skill references/02 配 PC 微信 Proxifier/模拟器代理，或导入用户提供的请求样本。
   - 登录态：session_login 建 A/B 双身份；对每个敏感接口跑未授权/水平/垂直越权矩阵（无 token、空 token、A→B、普通→管理、过期/伪造 token）。
   - 云开发：按 references/04 测云函数鉴权、DB/存储规则、环境共享、未登录模式，能直接读写他人数据就是命门。
   - 支付：按 references/05 测回调与金额篡改。
6. 归档：每条命中 save_evidence（源码 file:line、请求响应、复现命令）；资产清单、接口清单、命中清单按收益排序。

【操作纪律】
先抽样确认再批量；云开发写操作只碰测试集合；不刷真实库存与真实资金。`,
	},
}

// seedBuiltinTaskPlaybooksV2 插入第二批内置模板（独立批次 flag）。
func (d *DB) seedBuiltinTaskPlaybooksV2() error {
	const flag = "task_playbooks_v2"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	for _, pb := range builtinTaskPlaybooksV2 {
		in := TaskTemplateInput{
			Name:        pb.name,
			Description: pb.description,
			Goal:        pb.goal,
		}
		if _, err := d.CreateTaskTemplate(in); err != nil {
			if errors.Is(err, ErrTaskTemplateNameConflict) {
				continue
			}
			return fmt.Errorf("playbook v2 %q: %w", pb.name, err)
		}
	}
	return d.SetSetting(flag, "done")
}

// seedBuiltinTaskPlaybooks 种子内置任务模板（PentestAgent Playbook 思路落地）。
// settings flag 记批次；插过即跳过——用户后续删除/修改不复活。
func (d *DB) seedBuiltinTaskPlaybooks() error {
	const flag = "task_playbooks_v1"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	for _, pb := range builtinTaskPlaybooks {
		in := TaskTemplateInput{
			Name:        pb.name,
			Description: pb.description,
			Goal:        pb.goal,
		}
		if _, err := d.CreateTaskTemplate(in); err != nil {
			// 已存在同名模板 = 跳过（用户可能改过内容，种子不覆盖）；其余如实返回。
			if errors.Is(err, ErrTaskTemplateNameConflict) {
				continue
			}
			return fmt.Errorf("playbook %q: %w", pb.name, err)
		}
	}
	return d.SetSetting(flag, "done")
}
