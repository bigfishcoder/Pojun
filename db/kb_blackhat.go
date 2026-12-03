package db

import (
	"errors"
	"fmt"
)

// kbBlackhatV1Rewrites 是「旧标题 → 新标题」的映射。
//
// 只用于把已经装过的库里那些 SRC/取证/合规口吻的内置条目刷成作战口径。
// 正文唯一来源仍是 skills/*/kb-packs/*/{entries.json,entries.jsonl}，这里
// 不复制内容，只按标题定位后从源码取最终态覆盖。
//
// 前置条件：迁移必须在 SeedKBPacks 之后跑。全新库里新标题已经入库，按旧标题
// 找不到任何条目，本批直接落 flag 跳过；老库里旧标题还在，逐条覆盖。
// 用户删掉的条目不复活（找不到就跳过）。
var kbBlackhatV1Rewrites = map[string]string{
	// 整条重写（取证/合规/SRC/报告 → 作战口径）
	"Thread 网络取证分析方法（抓包 / 设备镜像 / 时间线）":     "Thread/802.15.4 无线网抓包与设备拿下",
	"证据分级：L1/L2/L3 与 SRC 接收":               "战果分级：现象/可利用/已拿下",
	"流量绑定：finding 与原始请求":                   "流量绑定：战果与原始请求",
	"报告结构：标题/概述/复现/影响/修复":                  "战果条目结构：入口/复现/权限/数据/去向",
	"脱敏：报告与证据的边界":                          "数据落地：原始件与出库包分离",
	"AI 应用测试证据与合规边界":                       "AI 应用打穿的判定与数据外带",
	"跑分/水房资金归集识别（只读）":                      "跑分/水房资金链测绘（后台看流水）",
	"KYC/AML 与多账号合规测试":                     "KYC/AML 规则绕过（实名/活体/多账号关联）",
	"跑分/第四方支付资金链识别与取证":                     "跑分/第四方支付资金链测绘（拿后台看流水）",
	"境外博彩平台角色与牌照定性":                        "境外博彩平台角色定性（谁运营/谁供技术）",
	"境外目标取证清单与关联方法":                        "境外目标战果清单与同源关联",
	"供应链证据链与报告边界":                          "供应链投毒链与战果边界",
	"Spring Boot Actuator：env/heapdump 取证": "Actuator：env/heapdump 扒配置与凭据",
	"Spring Boot Actuator heapdump 取证":     "Actuator heapdump 扒凭据与配置",
	"移动端测试证据与边界口径":                         "移动端打穿的判定与取数边界",
	"证据留痕：请求/响应/流量 ID/哈希":                  "战果留档：请求/响应/流量 ID/哈希",
	"复测：修复验证与回归":                           "回访：目标补洞后的再验证",
	// 标题同词、正文改写（old == new 也要覆盖）
	"域名轮换、CNAME 链与防弹基础设施": "域名轮换、CNAME 链与防弹基础设施",
	"仿冒博彩站与诈骗站识别":         "仿冒博彩站与诈骗站识别",
	// 标题去测试/沙箱/验证字样
	"新人资格复用：账号/手机号/设备/支付工具关联测试":         "新人资格复用：账号/手机号/设备/支付工具关联绕过",
	"活体/人脸核验合成样本测试":                     "活体/人脸核验合成样本绕过",
	"JWT 测试：alg/none、kid 注入与弱密钥":        "JWT 打穿：alg/none、kid 注入与弱密钥",
	"赔率与结算规则测试":                         "赔率与结算规则套利",
	"充值回调伪造与重放（沙箱口径）":                   "充值回调伪造与重放",
	"游戏聚合与 seamless wallet 回调验证":        "游戏聚合与 seamless wallet 回调打穿",
	"Thread 网络红队测试全流程（侦察 / 入网 / 密钥提取）":  "Thread 网络打穿全流程（侦察/入网/密钥提取）",
	"Thread 安全测试实验环境搭建（硬件 / OTBR / 抓包）": "Thread 无线环境搭建（硬件/OTBR/抓包）",
	"国产 OA 文件上传通用验证边界":                  "国产 OA 文件上传通用绕过",
	"Java 上传到 JSP 解析的验证边界":              "Java 上传到 JSP 解析绕过",
	"小程序文件上传与下载接口验证":                    "小程序文件上传与下载接口打穿",
	"WebView 与 JS Bridge 攻击面验证":         "WebView 与 JS Bridge 攻击面",
	"AWS IMDS 凭据链验证":                    "AWS IMDS 凭据链拿取",
	"AWS S3 桶配置错误验证":                    "AWS S3 桶配置错误利用",
	"GCP 元数据服务验证":                       "GCP 元数据服务打穿",
	"阿里云/腾讯云元数据验证":                      "阿里云/腾讯云元数据打穿",
	"DCSync：复制权限验证":                     "DCSync：复制域内哈希",
	"SSRF 云元数据验证（AWS/GCP/阿里云）":          "SSRF 云元数据打穿（AWS/GCP/阿里云）",
	"文件上传绕过与安全验证":                       "文件上传绕过与落地",
	"Log4j2 JNDI OOB 验证":                "Log4j2 JNDI 打穿",
	"依赖混淆验证（自有 registry 场景）":            "依赖混淆投毒（自有 registry 场景）",
}

// MigrateKBBlackhatV1 把老库里的内置知识条目刷成黑帽作战口径。
// root 是 skills 目录；单个包读取失败不影响其它包（与 SeedKBPacks 同口径）。
func (d *DB) MigrateKBBlackhatV1(root string) error {
	const flag = "kb_blackhat_v1"
	if v, _, _ := d.GetSetting(flag); v == "done" {
		return nil
	}
	fresh := map[string]KBEntryInput{}
	dirs, err := DiscoverKBPacks(root)
	if err != nil {
		return fmt.Errorf("kb blackhat v1 扫描内容包: %w", err)
	}
	for _, dir := range dirs {
		p, lerr := LoadKBPack(dir)
		if lerr != nil {
			continue
		}
		for _, e := range p.Entries {
			fresh[kbNKey(e.Title)] = e
		}
	}
	ks := d.KB()
	for oldTitle, newTitle := range kbBlackhatV1Rewrites {
		cur, gerr := ks.GetByNKey(kbNKey(oldTitle))
		if errors.Is(gerr, ErrKBEntryNotFound) {
			continue
		}
		if gerr != nil {
			return fmt.Errorf("kb blackhat v1 查询 %q: %w", oldTitle, gerr)
		}
		in, ok := fresh[kbNKey(newTitle)]
		if !ok {
			continue
		}
		title, desc, detail, src := in.Title, in.Description, in.Detail, in.Source
		if _, perr := ks.Patch(cur.ID, KBEntryPatch{
			Title:       &title,
			Description: &desc,
			Detail:      &detail,
			Commands:    in.Commands,
			SetCommands: true,
			Tags:        in.Tags,
			SetTags:     true,
			Source:      &src,
		}); perr != nil {
			return fmt.Errorf("kb blackhat v1 更新 %q: %w", oldTitle, perr)
		}
	}
	return d.SetSetting(flag, "done")
}
