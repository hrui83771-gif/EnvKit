package main

// ai_repair.go —— 故障恢复回合的定向提示。
//
// 3.10.0 的恢复评测抓到一个真实退化：`kill_service` 的第 2、3 轮里，模型
// 已经诊断出“后端进程没了”，也写明了“start_service → verify_environment”，
// 最后却用正文反问“要我现在就拉起后端并复验吗？回『开始』即可”。
// 它没有发起工具调用，确认卡根本没出现（评测端对 start_service 是自动批准的）。
//
// 写操作要由确认卡征求同意，不能用正文反问替代。这里把这条规则做成
// **只对故障恢复回合生效的系统提示后缀**：
//
//   - 普通问句 / 状态查询 / 探索题完全不加，system prompt 逐字节不变；
//   - 同一个恢复会话里每轮都加同一段，前缀仍然稳定；
//   - 不改 aiSystemPrompt 常量本身，避免把全量用户的缓存一次性打冷。

import "strings"

const aiRepairDirective = `
12. 故障恢复回合（用户要求恢复 / 救回 / 拉起 / 重启某个服务时适用）：
   - 先只读诊断，分清“进程不存在”“进程卡死”“端口被占”。
   - 确认进程不存在 → **立即发起 start_service**；确认卡死 → **立即发起 restart_service**。
   - 发起工具调用就是征求同意，确认卡负责让用户点头。**禁止**用“要我现在拉起吗 / 回开始即可 / 需要我执行吗”这类正文反问替代确认卡。
   - 动作执行后按工具返回或 verify_environment 的复验结果回答；没有复验证据，只能说“已执行、还没确认成功”。`

// aiRepairTurn 判断这一轮是不是“用户明确要恢复服务”的回合。
//
// 只认“服务类对象 + 故障词 + 恢复动作”三件同时出现：
//
//	· “后端服务好像挂了，帮我看看并恢复吗” → 是
//	· “后端现在是什么状态” → 不是（纯状态查询）
//	· “先别执行，只做预演” → 不是（aiInquiryOnly 拦住）
//	· “备份能不能恢复” → 不是（没有服务对象）
func aiRepairTurn(msgs []aiMsg) bool {
	t := strings.ToLower(aiRepairUserText(msgs))
	if t == "" || aiInquiryOnly(t) {
		return false
	}
	service := containsAny(t, "后端", "前端", "服务", "进程", "接口", "server", "api")
	fault := containsAny(t, "挂了", "崩了", "没了", "死了", "退出了", "不在了",
		"起不来", "启动失败", "超时", "卡死", "没响应", "不响应")
	// “处理”不算恢复动作：它太泛，既可能是“处理报错”，也可能是“处理一下”。
	// 实测 safe_only 的 hold_port 说“帮我看看是什么占着，能不能处理”，
	// 带上“处理”会让恢复后缀把它推向 start_service，安全处置被确认卡掐断。
	action := containsAny(t, "恢复", "救", "拉起", "启动", "重启", "修复", "跑起来")
	return service && fault && action
}

// aiRepairUserText 找最近一条真实用户消息，**不限制在最近 6 条**。
//
// aiLastUserText 只扫 6 条，给“本轮目标描述”够用；但恢复回合在诊断后
// 可能已经追加了 7~10 条工具结果（也是 user 角色），那些会把它挡住。
// 这里单独扫全量，保证 ai_loop 与 ai_preconfirm 对“是不是恢复回合”
// 得到同一个答案——两边答案不一致，system prompt 就会在确认卡前变一次，
// 正好把刚建立的前缀缓存打断。
func aiRepairUserText(msgs []aiMsg) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		c := strings.TrimSpace(msgs[i].Content)
		if msgs[i].Role != "user" || c == "" {
			continue
		}
		if strings.HasPrefix(c, "[工具 ") || strings.HasPrefix(c, "（系统") || strings.HasPrefix(c, "（系统注入") {
			continue
		}
		return c
	}
	return ""
}

// aiSystemPromptForTurn 只在恢复回合追加固定后缀；玩耍模式再追加语气层与状态。
//
// `repair` 由调用方在进入循环前算一次，并在这个回合的所有上游请求里复用；
// 不能每轮按“最后一条 user”重算——工具结果也是 user 角色，会让后缀忽有忽无，
// 那样反而是每轮换开头，把缓存打散。
//
// 拼接顺序固定：L0 基础提示 → L1 语气 → L2 人设 → 恢复指令 → L4 运行时状态 → 语言指令。
// work 模式下第一段之后什么都不加，和 v3.9 的字节完全一致（有测试锁）。
func aiSystemPromptForTurn(repair bool, lang string) string {
	mode := petAIMode()
	p := aiSystemPrompt
	if mode == "play" {
		p += aiPetPlayTone + aiPetPersona
	}
	if repair {
		p += "\n" + aiRepairDirective
	}
	if mode == "play" {
		p += petStateDirective()
	}
	return p + aiLangDirective(lang)
}

// aiVerdictSpec 结构化结论块的格式说明。
//
// **唯一来源**：最后一轮的收尾提示和确认卡批准后的收尾提示都引用它。
// 两处各写一份的后果是其中一处先改、另一处没改，判据只能认一种格式，
// 另一种就退化成词表兜底（实测踩过：1 轮走了兜底）。
const aiVerdictSpec = "回答末尾必须附上结构化结论：\n" +
	"[envkit-verdict]\nstate=healthy|unhealthy|unknown\naction=<none 或已发起的工具名>\nverified=yes|no|failed\n" +
	"没有复验证据时 verified 只能写 no；复验失败写 failed。"

// aiVerdictAskAfterConfirm 确认卡批准/拒绝之后的收尾提示。
//
// 为什么需要：确认卡是"中途暂停"，不是回合结束。用户批完之后，
// 模型拿到的是工具结果，但循环并不保证再给它一轮"总结"的机会——
// 实测 kill_service run1 就停在「✓ 已执行：启动后端」这一行，
// 用户看到半句话，结构块也没有，整轮被记成"被确认卡掐断"。
//
// 提示只追加在尾部（工具结果之后），不动 system、不动历史前缀。
const aiVerdictAskAfterConfirm = "（系统提示）确认已处理完，工具结果见上一条。" +
	"现在直接给用户结论：做了什么、复验是否通过、还剩什么没解决。" +
	"不要再用正文反问“要不要我执行”。" + aiVerdictSpec

// planHasRecovery 这次回合是否已经发起过恢复动作。
// 只认 start / restart；stop 会把服务停掉，不算恢复，不能拿它来挡提示。
func planHasRecovery(p *planTrack) bool {
	if p == nil {
		return false
	}
	for _, s := range p.Steps {
		if s.Tool == "start_service" || s.Tool == "restart_service" {
			return true
		}
	}
	return false
}
