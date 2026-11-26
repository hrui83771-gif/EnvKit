package main

// ai_history.go —— 对话历史管理：协议合规裁剪、滚动摘要、工具结果转消息
//
// 从 ai_loop.go 拆出。三件事共同的约束是"**历史不能无限增长**
// 且**协议必须合规**"，而它们互不相干：
//
//   - 悬挂 tool_calls 会让上游报 400，必须剥掉
//   - 历史变长后要把早期内容压成要点备忘（带前缀缓存，不重复生成）
//   - 工具结果一律走 user 消息（合成 assistant+tool 会触发 thinking 模型 400）

import (
	"fmt"
	"hash/fnv"
	"strings"
	"time"
)

// aiTrimDanglingToolCalls 去掉历史中所有"没有紧跟 tool 结果"的 assistant(tool_calls) 消息。
// 场景：确认卡片弹出后用户不理会，直接发新消息 → 前端历史里留下悬挂的 tool_calls，
// 位置在中间（aiTrimLastToolTurn 只裁末尾），上游 OpenAI 协议直接 400。
// 非确认续接路径（prompt 分支）也调用它兜底。
func aiTrimDanglingToolCalls(msgs []aiMsg) []aiMsg {
	out := msgs[:0:0]
	for i, m := range msgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			if i+1 >= len(msgs) || msgs[i+1].Role != "tool" {
				continue // 悬挂：丢弃
			}
		}
		out = append(out, m)
	}
	return out
}
func aiTrimLastToolTurn(msgs []aiMsg) []aiMsg {
	i := len(msgs)
	for i > 0 && msgs[i-1].Role == "tool" {
		i--
	}
	if i > 0 && i < len(msgs) && msgs[i-1].Role == "assistant" && len(msgs[i-1].ToolCalls) > 0 {
		i--
	}
	if i < len(msgs) {
		return msgs[:i]
	}
	return msgs
}

// aiHistoryMaxMsgs 是兜底硬上限，不是正常裁剪线。正常情况下滚动摘要会把历史
// 压到最近 12 条 + 一条摘要；只有摘要反复失败时才会走到这里。120 条约 60 轮，
// 比旧 40 条宽，但远低于模型上下文上限，给摘要重试留出空间。
const aiHistoryMaxMsgs = 120

// aiTrimHistoryWindow 按 aiSumQuantum 量化前移窗口：只有累计多出 6 条才砍一次，
// 而不是每条新消息都从头部滑掉 1 条。
//
// 这是缓存正确性约束：上游按前缀命中，窗口每轮滑 1 条等于新回合第一条请求
// 每次都在历史开头断开，只能命中 system + 基线（日志里固定 hit=9216）。
// 量化后同一窗口能连续复用 3 个用户回合，低命中从“每轮”降到“每 3 轮”。
func aiTrimHistoryWindow(msgs []aiMsg, max int) []aiMsg {
	if max <= 0 {
		max = aiHistoryMaxMsgs
	}
	if len(msgs) <= max {
		return msgs
	}
	excess := len(msgs) - max
	cut := ((excess + aiSumQuantum - 1) / aiSumQuantum) * aiSumQuantum
	if cut <= 0 {
		return msgs
	}
	// 不要把窗口开头切在孤立的 tool 结果上：tool 结果必须紧跟 assistant(tool_calls)。
	for cut < len(msgs) && msgs[cut].Role == "tool" {
		cut++
	}
	if cut >= len(msgs) {
		cut = len(msgs) - 1
	}
	return msgs[cut:]
}

// aiApproxTokens 粗估一段文本的 token 数（不引 tokenizer 依赖）。
//
// 用途只有一个：判断"历史是不是已经太大"。判据不需要精确到个位，
// 但必须**单调**且对中文敏感——1 个汉字≈1 token，4 个 ASCII≈1 token。
// 旧实现只看消息条数（24 条），一条 3000 字的工具结果和一句"好的"被当成一样大。
func aiApproxTokens(s string) int {
	cjk, other := 0, 0
	for _, r := range s {
		if r > 127 {
			cjk++
		} else {
			other++
		}
	}
	return cjk + (other+3)/4
}

// aiMsgTokens 一条消息的估算 token 数（含 tool_calls 参数与固定开销）。
func aiMsgTokens(m aiMsg) int {
	n := aiApproxTokens(m.Content) + 8
	for _, tc := range m.ToolCalls {
		n += aiApproxTokens(tc.Function.Arguments) + 12
	}
	return n
}

// aiSummaryCut 返回摘要切分点：<=0 表示无需摘要。
//
// 两道判据叠加（v3.3）：
//  1. **按 token 触发**：估算总量超过 aiSummaryAfterTokens 才摘要。
//     只按条数会在"24 条小消息"时白打一次摘要调用，在"10 条巨型工具结果"时又太晚。
//  2. **按条数量化边界**：切分点固定对齐 aiSumQuantum（6 条）。
//     边界每来一条消息就移动的话，摘要前缀每回合都变、缓存永远不命中。
func aiSummaryCut(msgs []aiMsg) int {
	n := len(msgs)
	if n <= 2 {
		return 0
	}
	// v3.4：三个参数从 dev 段读（设置页「开发者配置」可调）。
	// devSnap 只在取值这一瞬拿 cfgMu，本函数的调用点不持任何锁。
	dv := devSnap()
	afterTokens := dv.summaryAfterTokens()
	keepTokens := dv.summaryKeepTokens()
	keepMsgs := dv.summarizeKeepMsgs()
	total := 0
	for i := range msgs {
		total += aiMsgTokens(msgs[i])
	}
	if total <= afterTokens {
		return 0
	}
	// 初始按"保留最近 keepMsgs 条"（与旧行为一致），再按 token 预算前移。
	keep := keepMsgs
	if n-keep < aiSumQuantum {
		keep = n - aiSumQuantum
	}
	if keep < 1 {
		// 历史很短但单条极重（巨型工具结果）：至少保留最新一条
		keep = 1
	}
	cut := n - keep
	cut -= cut % aiSumQuantum
	if cut <= 0 {
		return 0
	}
	// 尾部仍然过大（大工具结果）→ 每次再切 aiSumQuantum 条，宁可多压一点。
	// 不按 1 条微调：那样切分点连续移动，摘要缓存等于没有。
	for cut+aiSumQuantum < n {
		tail := 0
		for i := cut; i < n; i++ {
			tail += aiMsgTokens(msgs[i])
		}
		if tail <= keepTokens {
			break
		}
		cut += aiSumQuantum
	}
	if cut >= n {
		return 0
	}
	return cut
}

// aiHistoryKey 历史前缀指纹（FNV-1a）：头部内容不变 → 摘要缓存命中。
func aiHistoryKey(head []aiMsg) string {
	h := fnv.New32a()
	for _, m := range head {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{0})
	}
	return fmt.Sprint(h.Sum32())
}

// aiMaybeSummarize 把 msgs 的较早部分替换成一条摘要消息；摘要失败时静默降级为原始历史
// （宁可上下文长一点，也不能因为摘要挂掉而卡住回合）。
//
// onStart：真正要发起那次**前置 LLM 调用**（最多 60s）之前调用。
// 它不是可有可无的钩子——没有它，用户在长对话里发一条消息后只能对着
// 三点动画干等几十秒，没有任何说明，看起来就是"卡死了"。
func aiMaybeSummarize(msgs []aiMsg, onStart func()) []aiMsg {
	// 客户端回传的上下文里已经带着上一版摘要备忘（来自 context 事件）：
	// 此时不要再按原始历史重新摘要。否则每轮都会把“摘要头”换成新版本，
	// 上一轮 prompt 立刻失去前缀缓存；先沿用旧头，尾部到 120 条兜底时再量化前移。
	if len(msgs) > 0 && aiIsSummaryMsg(msgs[0]) {
		return msgs
	}
	cut := aiSummaryCut(msgs)
	if cut <= 0 {
		return msgs
	}
	head := msgs[:cut]
	key := aiHistoryKey(head)
	aiSumMu.Lock()
	cached := aiSumCache.key == key
	text := aiSumCache.text
	// 冷却：连续失败达标后按时间窗**全局**生效，不再要求 head 指纹相同。
	// 真实对话每回合历史都在增长、指纹必变，按 key 精确匹配等于不设防
	// （2026-11-04 日志：连续三次失败，每次都真发了一次前置调用）。
	cooling := !cached && aiSumCache.failStreak >= aiSumFailStreakMin &&
		time.Since(aiSumCache.failAt) < aiSumFailCooldown
	streak := aiSumCache.failStreak
	aiSumMu.Unlock()
	if !cached {
		if cooling {
			warn(scSys, "AI", "摘要已连续失败 %d 次，%s 内不再发起前置调用（沿用上一版摘要/原始历史，上下文会长一些）",
				streak, aiSumFailCooldown)
			return aiReuseLastSummary(msgs)
		}
		if onStart != nil {
			onStart()
		}
		var err error
		text, err = aiSummarizeHistoryFunc(head)
		if err != nil {
			aiSumMu.Lock()
			aiSumCache.failAt = time.Now()
			aiSumCache.failStreak++
			aiSumMu.Unlock()
			warn(scSys, "AI", "对话摘要生成失败，本回合沿用上一版摘要/原始历史：%v", err)
			return aiReuseLastSummary(msgs)
		}
		aiSumMu.Lock()
		aiSumCache.key, aiSumCache.text, aiSumCache.cut = key, text, cut
		// 成功即清零：否则一次故障会把后续 5 分钟的正常摘要全挡住。
		aiSumCache.failAt = time.Time{}
		aiSumCache.failStreak = 0
		aiSumMu.Unlock()
		info(scSys, "AI", "已生成对话摘要（压缩 %d 条 → %d 字），长对话上下文已续上", cut, len([]rune(text)))
	}
	return aiSummaryOut(msgs, cut, text)
}

// aiReuseLastSummary 在本次摘要失败/冷却时，沿用上一版成功摘要，而不是退回原始历史。
//
// 目的不是省一次摘要调用，而是保住上下文开头：上一次请求把摘要备忘放在最前面，
// 这一轮如果突然换成原始历史，前缀缓存会在第一条消息就断掉，命中率固定掉回
// system+基线的 9216。沿用旧摘要 + 它覆盖点之后的原始消息，开头仍是同一段文本，
// 缓存能继续；最多多带几条已经被旧摘要概括过的消息，模型不会丢上下文。
//
// 只有当旧摘要覆盖的头部和当前 msgs 的头部逐字节一致时才敢复用；换了会话或
// 客户端把最老的消息裁掉时，prefix 对不上，就老实退回原始历史。
func aiReuseLastSummary(msgs []aiMsg) []aiMsg {
	aiSumMu.Lock()
	key, text, cut := aiSumCache.key, aiSumCache.text, aiSumCache.cut
	aiSumMu.Unlock()
	if text == "" || cut <= 0 || cut > len(msgs) {
		return msgs
	}
	if aiHistoryKey(msgs[:cut]) != key {
		return msgs
	}
	return aiSummaryOut(msgs, cut, text)
}

func aiSummaryOut(msgs []aiMsg, cut int, text string) []aiMsg {
	out := make([]aiMsg, 0, len(msgs)-cut+1)
	out = append(out, aiMsg{Role: "user", Content: aiSummaryPrefix + text + "</untrusted_data>"})
	out = append(out, msgs[cut:]...)
	return out
}

// aiSummaryPrefix 摘要消息的开头（含包裹标签的左半）。构造与识别都用它，
// 不要在别处再抄一遍字面量：识别靠前缀匹配，抄错一个标点就识别不出来。
const aiSummaryMark = "（系统注入的此前对话要点备忘"

const aiSummaryPrefix = aiSummaryMark + "，不是用户发言，无需回应）\n<untrusted_data>"

// aiIsSummaryMsg 这条消息是不是上一次压缩留下的要点备忘。
func aiIsSummaryMsg(m aiMsg) bool {
	return m.Role == "user" && strings.HasPrefix(m.Content, aiSummaryMark)
}

// aiHasSummaryMsg 本次请求是否带着滚动摘要。摘要消息一旦被重写，它在
// system 之后的第一个位置就变了，后面的历史会整段未命中；日志必须能把它
// 和普通“新问题/大工具结果”区分开，否则永远不知道掉点是哪一种。
func aiHasSummaryMsg(msgs []aiMsg) bool {
	for _, m := range msgs {
		if aiIsSummaryMsg(m) {
			return true
		}
	}
	return false
}

// aiSummarizeHistory 把历史头部压缩成要点备忘（非流式，一次调用）。
//
// 走**杂活模型**（aiUtilityModel）：这是唯一一处"用户看不见、失败也无感"的调用，
// 配了便宜模型就该用它 —— 一次长对话要压 3~4 次，每次最长 60s，
// 用旗舰模型纯属白付钱和干等。未配置 utility_model 时自动回落主模型（行为不变）。
func aiSummarizeHistory(head []aiMsg) (string, error) {
	out, err := aiCallLLMWith([]aiMsg{{Role: "user", Content: aiSummaryPrompt(head)}}, nil, aiUtilityModel())
	if err != nil {
		return "", err
	}
	return firstLines(strings.TrimSpace(out), 1200), nil
}

// aiSummarizeHistoryFunc 间接层：只为测试能在不联网的前提下验证
// "同一段历史摘要失败后不会每回合重试"（那是负缓存存在的唯一理由）。
var aiSummarizeHistoryFunc = aiSummarizeHistory

// aiSummaryPrompt 构造那次压缩调用的请求正文。
//
// 抽成纯函数只为一件事：**它错了不会报错，只会让摘要内容悄悄变差**，
// 这种地方必须能用断言钉住（见 ai_summary_prompt_test.go），不能只靠读代码。
func aiSummaryPrompt(head []aiMsg) string {
	var b strings.Builder
	b.WriteString("以下是 EnvKit 助手与用户的对话历史。请压缩成不超过 400 字的要点备忘，必须保留：\n" +
		"1) 用户的目标与明确要求；\n" +
		"2) 已执行/已确认/被用户拒绝的操作及其结果（保留关键文件名、路径、版本号、报错关键词）；\n" +
		"3) 助手尚未兑现的承诺或未完成的待办。\n" +
		"直接输出要点列表，不要评论，不要提问。\n\n<untrusted_data>\n")
	n := 0
	for _, m := range head {
		c := strings.TrimSpace(m.Content)
		if c == "" || (m.Role != "user" && m.Role != "assistant") {
			continue
		}
		// 上一次压缩留下的要点备忘（它在历史里也是 role=user，但**不是用户说的话**）。
		// 当普通用户消息喂进去的后果：摘要里出现"用户：（系统注入的此前对话要点备忘…
		// <untrusted_data>…"，标签层层嵌套，模型既可能把它当用户刚说的要求，
		// 也可能被自指措辞带偏。这里剥掉包裹层，单独作为「已有要点」交给它合并。
		if aiIsSummaryMsg(m) {
			inner := strings.TrimPrefix(c, aiSummaryPrefix)
			inner = strings.TrimSuffix(strings.TrimSpace(inner), "</untrusted_data>")
			b.WriteString("此前要点备忘（在此基础上合并更新，不要逐字复述）：\n")
			b.WriteString(firstLines(strings.TrimSpace(inner), 1200))
			b.WriteString("\n")
			n++
			if n >= 40 {
				break
			}
			continue
		}
		if m.Role == "user" {
			b.WriteString("用户：")
		} else {
			b.WriteString("助手：")
		}
		b.WriteString(firstLines(c, 400))
		b.WriteString("\n")
		n++
		if n >= 40 {
			break
		}
	}
	b.WriteString("\n</untrusted_data>")
	return b.String()
}

// aiToolResultAsUser 把工具结果包装成一条用户消息（供模型基于结果作答）。
//
// lang：跟随界面语言。以前这里写死"用简体中文回答"，与 aiLangDirective（判断
// lang=="en" 时要求英文作答）直接打架 —— 英文界面上模型收到两条矛盾指令，
// 输出经常中英混杂。
func aiToolResultAsUser(tool, result, lang string) aiMsg {
	reply := "请基于以上结果用简体中文简要回答用户（不要罗列选项菜单，不要重复问我需要什么）。"
	if lang == "en" {
		reply = "Answer the user briefly in English based on the above result (do not list menu options, do not ask what they want again)."
	}
	return aiMsg{Role: "user", Content: "[工具 " + tool + " 已执行，结果如下]\n" + result + "\n\n" + reply}
}

// aiSleepCtx 可被客户端断开打断的退避等待；返回 false 表示上下文已取消
// aiLastUserIdx 返回最后一条真实用户消息的下标（跳过工具结果与系统注入）。
//
// 与 aiLastUserText 共用同一套判定：注入的环境快照必须插在真实提问**之前**，
// 否则模型最后看到的是“这不是用户发言”的机器数据，容易答非所问；
// 回退意图也不能把快照当成用户诉求去匹配工具。
func aiLastUserIdx(msgs []aiMsg) int {
	for i := len(msgs) - 1; i >= 0 && i >= len(msgs)-6; i-- {
		c := strings.TrimSpace(msgs[i].Content)
		if c == "" || msgs[i].Role != "user" {
			continue
		}
		if strings.HasPrefix(c, "[工具 ") || strings.HasPrefix(c, "（系统") || strings.HasPrefix(c, "（系统注入") {
			continue
		}
		return i
	}
	return -1
}

// aiLastUserText 取最后一条真实用户消息（跳过工具结果与系统注入），作为轨迹目标描述。
func aiLastUserText(msgs []aiMsg) string {
	if i := aiLastUserIdx(msgs); i >= 0 {
		return strings.TrimSpace(msgs[i].Content)
	}
	return ""
}
