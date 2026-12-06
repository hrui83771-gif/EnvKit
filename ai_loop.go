package main

// ai_loop.go —— AI 对话主循环：流式转发 + 工具调用调度
//
// 读工具自动执行；写工具转确认流程（本轮结束，用户确认后带 confirm 续接）。
//
// ## 为什么只剩这些
//
// 原文件 1130 行、7 种职责混在一起，每次改主循环都要在 1130 行里定位。
// 按职责边界拆成：
//
//	ai_sse.go       SSE 写入 / 连接就绪 / 收尾 / 客户端断开检测
//	ai_intent.go    意图判定（确定性匹配，模型失灵时仍能工作）
//	ai_history.go   历史裁剪 / 滚动摘要 / 工具结果转消息
//
// **纯搬迁**：没改任何函数体、没改函数名、没改调用点。
// 拆分的判据是职责边界而不是行数——ai_intent.go 里的关键词表
// 以后还会长，它与主循环本就不该在同一个文件里互相干扰。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// aiChatMu 保证同一时刻只有一条 /api/ai/chat 在跑（见 handleAIChat 内注释）。
var aiChatMu sync.Mutex

// envStateNotice 环境快照的固定前言，主循环与补答两条路径共用（各写一份必然漂移）。
//
// 为什么要把「当前时间」塞进这里：快照里的 at 是**那次检测发生的时刻**，可能是
// 昨天 23:19 的缓存值。实测（2026-12-02 20:31）玩耍模式把 20:31 说成「23 点多了」，
// 就是把链端快照的 at 当成了现在。时间没有别的来源可用 —— L0 是共享前缀，
// 不能塞一个每轮都变的字符串进去（会把所有用户的缓存打冷）。
func envStateNotice() string {
	return "（系统注入的当前环境快照，仅供你了解最新状态，不是用户发言，无需回应。后续步骤可能已变化，过期值不要当现状；" +
		"需要最新状态请调用工具。当前本机时间是 " + time.Now().Format("2006-01-02 15:04") +
		"，凡涉及「现在几点 / 今天 / 过了多久」只认这一条；快照与日志里各处的 at、时刻都是那次检测发生的时刻，不是现在）\n<env_state>"
}

func handleAIChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	// ===== 串行化（v3.3）：同一时刻只允许一条对话在跑 =====
	//
	// 这不是"怕慢"，是**数据正确性**：主循环依赖多个全局槽位做跨步骤传递——
	//   · lastVerify（复验结论，取走即清零）；
	//   · aiGrantReset() 在每个请求开头清空**全局**批量授权；
	//   · aiWaiter 单槽（ai_wait.go），第二个请求会把第一个的等待者顶掉；
	//   · aiStartVerify / svcRecordCrash 等服务状态记账。
	// 两个标签页并发（或旧流未结束时重试）会让 A 的复验徽章发到 B 的流里、
	// 把 B 正在进行的批量授权清掉、让 A 的确认卡永远等不到。
	//
	// 对话本身就是串行交互，第二条并发请求没有正确语义 —— 直接明确拒绝，
	// 而不是阻塞挂着（SSE 流一跑就是几分钟，挂着只会让用户以为卡死）。
	// 确认投递走独立端点 /api/ai/confirm，不在这里排队，就地等待不受影响。
	if !aiChatMu.TryLock() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"type":"error","text":"已有一条 AI 对话在进行中（另一个标签页？），请等它结束或点「停止」"}`))
		return
	}
	defer aiChatMu.Unlock()
	// 手机端走只读模式。标志**必须在拿到锁之后**才写：上面 TryLock 失败的请求
	// 直接 409 返回，如果那时也置位，就会把桌面上正在跑的那一轮降级成只读。
	aiReadOnly.Store(lanMarked(r))
	defer aiReadOnly.Store(false)
	usage := aiUsage{} // 空请求错误路径不会产生用量，这里只为复用统一的收尾 helper
	var body aiChatReq
	// ===== 读取顺序是**有讲究的**：先读体，再动响应头 =====
	//
	// 真实故障（2026-10-25，修了一整轮才定位）：这里原来第一行就是 aiChatReady()，
	// 它会把 SSE 响应头 flush 出去，**然后**才去读请求体。实测（浏览器 + 真实网络）：
	//   · 先读体后响应：发送 5476 / 收到 5476  ✅
	//   · 先响应后读体：发送 5476 / 收到 0    ❌（响应先到，Go 丢弃未读的请求体，
	//                                        浏览器也不再发送剩余部分）
	// 于是每一条对话请求都"头到了、body 0 字节"，服务端只能用兜底头恢复 6 条消息 →
	// 模型失忆（表现为反复问"你要我做什么"）+ 缓存命中率被钉死在 85%。
	// httptest 复现不了它：没有真实网络，body 早已在内存里。
	//
	// 结论：**任何"先写响应、后读 body"的 handler 都有这个坑**，读体必须排在第一位。
	// 读 limit+1：超限**必须显式报错**，不能静默截断——截断后的 JSON 解析
	// 失败只是让 decErr 变成一行日志，前端会以为"服务端收到了 0 条消息"，
	// 表现为模型对着半截历史失忆（这个坑上面那段注释已经付过一次学费）。
	const maxChatBody = 16 << 20
	raw, readErr := io.ReadAll(io.LimitReader(r.Body, maxChatBody+1))
	if readErr != nil {
		warn(scSys, "AI", "读取请求体失败（%v）：已读到 %d 字节 / Content-Length=%d —— 连接在传输中途断了",
			readErr, len(raw), r.ContentLength)
	}
	if len(raw) > maxChatBody {
		warn(scSys, "AI", "请求体超过上限（%d 字节 > %d），已拒绝", len(raw), maxChatBody)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"type":"error","text":"请求体过大（超过 16MB），已拒绝。请新开一个对话（点「清空」）再试"}`))
		return
	}
	decErr := json.Unmarshal(raw, &body)
	msgs := body.Messages
	declaredLen := strings.TrimSpace(r.Header.Get("X-EnvKit-Body-Len"))
	if declaredLen != "" && len(raw) > 0 {
		if n, cerr := strconv.Atoi(declaredLen); cerr == nil && n != len(raw) {
			warn(scSys, "AI", "请求体长度不符：客户端声明 %d 字节，服务端实收 %d 字节（Content-Length=%d）——中间层可能在截断",
				n, len(raw), r.ContentLength)
		}
	}

	// v2.2 M9：一次 AI 对话 = 一条任务轨迹。此后本次会话内的所有审计记录
	// 自动带上 trace_id，"AI 是不是在瞎试"才成为可统计的问题。
	//
	// v2.7 修正：原先这里是 `traceOutcome := "aborted"` 且**从未被赋值**——
	// 结局由 aiRunLoop 通过 traceSetOutcome 写进 traceOutcomeBox，
	// endTrace 收尾时优先取 box 里的判定，这里的 outcome 只作兜底。
	// 实测该死变量导致 305 条轨迹 outcome 100% 是 aborted，
	// 任何依赖结局的统计（成功率/恢复率/失败率）恒等于同一个值。
	traceID := beginTrace(aiLastUserText(msgs), actAI)
	defer endTrace(outAborted)

	// 行动绑定（Phase 1 T2）：请求带 mission_id 时，本回合就是该行动的执行回合。
	// settle 注册在 endTrace 之后 → LIFO 先于 endTrace 跑，能读到结局 box。
	// 绑定失败只告警不阻断（见 aiMissionBind 注释）。
	if aiMissionBind(body.MissionID, traceID) {
		defer aiMissionSettle()
	}

	// 实测：某些本机代理/预览容器会剥掉 POST body（服务端表现为 decode 出 0 条消息，
	// 模型因此对着"空输入+环境状态"自说自话，用户以为 AI 不听话）。鉴权令牌走请求头
	// 能完好穿过，所以前端把"最近几条消息 + 确认回执"放进 X-EnvKit-Chat-Fallback 头兜底。
	//
	// v3.2：兜底从"只恢复最后一句"升级为"恢复最近若干条"。
	// 原因很实在：只恢复一句 = 模型当场失忆，于是它会**重新问一遍**（实测那些
	// "检测到菜单式无效回复"就是它失忆后的反应），而这一轮的缓存也全废。
	// 顺带把两种丢失分开记日志：空 body / 解析失败，否则永远查不出是哪一种。
	recovered := 0
	if (decErr != nil || len(msgs) == 0) && body.Confirm == nil {
		// 这一行是**判决书**：客户端说它发了 N 字节，服务端实际只收到 M 字节。
		// N>0 且 M==0 → 中间层整个吃掉；N>M>0 → 截断；N==0 → 客户端自己发的空 body。
		if declaredLen == "" {
			declaredLen = "（未声明）"
		}
		warn(scSys, "AI", "请求体未到达：客户端声明 %s 字节，服务端实收 %d 字节（Content-Length=%d）",
			declaredLen, len(raw), r.ContentLength)
		if decErr != nil {
			warn(scSys, "AI", "请求体解析失败（%v）——按丢失处理", decErr)
		}
		if fbRaw, ferr := url.QueryUnescape(r.Header.Get("X-EnvKit-Chat-Fallback")); ferr == nil && fbRaw != "" {
			var fb struct {
				Last    string        `json:"last"`
				Recent  []aiRecovered `json:"recent"`
				Confirm *aiConfirmReq `json:"confirm"`
				Lang    string        `json:"lang"`
			}
			if json.Unmarshal([]byte(fbRaw), &fb) == nil {
				body.Confirm = fb.Confirm
				if body.Lang == "" {
					body.Lang = fb.Lang
				}
				if len(msgs) == 0 {
					// 优先用 recent（能续上上下文）；没有就退回 last（至少能答这一句）
					if n := len(fb.Recent); n > 0 {
						for _, m := range fb.Recent {
							if m.Role != "user" && m.Role != "assistant" {
								continue
							}
							if strings.TrimSpace(m.Content) == "" {
								continue
							}
							msgs = append(msgs, aiMsg{Role: m.Role, Content: m.Content})
						}
						recovered = len(msgs)
					}
					if recovered == 0 && fb.Last != "" {
						msgs = []aiMsg{{Role: "user", Content: fb.Last}}
						recovered = 1
					}
					if recovered > 0 {
						warn(scSys, "AI", "请求体未到达（被本机代理/预览容器拦截），已用回退头恢复 %d 条消息", recovered)
					}
				}
			}
		}
	}
	// 请求体已经读完（这一步绝不能提到前面去，见函数开头那段注释），现在才动响应头。
	fl, ok := aiChatReady(w)
	if !ok {
		return
	}
	// 仍然拿不到任何用户内容：显式报错，绝不静默地把空输入丢给模型空转
	if len(msgs) == 0 && body.Confirm == nil {
		sseWrite(w, fl, map[string]any{"type": "error", "text": "AI 收到空请求：请求体未到达服务端" +
			"（通常是被本机代理或嵌入预览容器拦截）。请用系统浏览器直接打开控制台地址后重试。"})
		sseDoneUsageCtx(w, fl, &usage, msgs)
		return
	}
	if recovered > 0 {
		// 让界面知道"这次是降级恢复的"：用户有权知道他刚才那段上下文没送达。
		sseWrite(w, fl, map[string]any{"type": "body_recovered", "messages": recovered})
	}
	// 悬挂的 assistant(tool_calls)（用户无视确认卡片直接发新消息、或确认续接的历史回传）
	// 会让上游 OpenAI 协议报 400，统一剥掉（协议里工具结果一律走 aiToolResultAsUser）。
	msgs = aiTrimDanglingToolCalls(msgs)
	// 滚动摘要：历史变长后把较早的部分压缩成要点备忘（按前缀缓存，不每回合重复生成），
	// 必须在下面的 120 条兜底上限之前做——否则最早的用户目标会被无感截断，模型显得健忘。
	// 摘要是一次**静默的前置 LLM 调用**（httpAPI 的 60s 超时）：不发 wait 事件的话，
	// 用户只看到"思考中"三点动画干等，第一反应就是"卡死了，刷新一下"。
	// budget 传 httpAPI.Timeout 而不是写 60：上限只有一份真源，改超时不用改这里。
	msgs = aiMaybeSummarize(msgs, func() {
		sseWait(w, fl, "summary", httpAPI.Timeout)
	})
	if len(msgs) > aiHistoryMaxMsgs {
		msgs = aiTrimHistoryWindow(msgs, aiHistoryMaxMsgs)
	}
	// 图片附件：把引用（id）读盘成 data URL。放在裁剪之后，只给真正还要发出去的消息读盘；
	// 只让最近几条带图消息携带图片，更早的换成文字占位（历史每轮重发，一张图 1024 token）。
	msgs = aiAttachHydrate(msgs)
	// 文档附件：把引用（id）读盘拼回正文。同理放在裁剪之后 —— 被裁掉的消息不必读盘。
	// 正文拼进 Content 而不是换消息形状：换形状会让所有请求的字节前缀都变，
	// 上游的上下文缓存（按前缀命中）会整体失效。
	msgs = aiDocHydrate(msgs)
	// 确认回执：执行（或拒绝）写工具，然后继续对话
	result := ""
	confirmed := false
	if body.Confirm != nil {
		confirmed = true
		// T1.1：裁决（纯函数）+ 应用（审计/执行/SSE）分开——
		// 授权依据、参数防篡改、闸门重过全在 aiConfirmGate 里，可单测。
		d := aiConfirmGate(body.Confirm.Tool, body.Confirm.ToolCallID,
			body.Confirm.Approved, body.Confirm.Args)
		d.Batch = body.Confirm.Batch && d.Proceed
		result = aiConfirmApply(w, fl, body.Confirm.Tool, d)
		if d.Batch {
			// 旧路径（客户端没走原地等待）上开批量授权：本请求内后续同类步骤不再弹卡。
			// 这条路径每次确认都是一个新请求，所以授权实际只在"确认后的那一段"有效——
			// 仍然比没有好，但主战场是新路径。
			if left, ok := aiGrantOpen(body.Confirm.Tool); ok {
				auditNow(actAI, "ai_grant_open", body.Confirm.Tool, "", resOK, "left="+itoa(left))
				sseWrite(w, fl, map[string]any{"type": "grant_open", "tool": body.Confirm.Tool,
					"left": left, "label": aiGrantLabel(body.Confirm.Tool)})
			}
		}
		// 不合成 assistant(tool_calls)+tool（thinking 模型要求回传 reasoning_content，合成消息会 400），
		// 改为剥掉该回合并用一条 user 消息把结果交给模型。
		msgs = aiTrimLastToolTurn(msgs)
		msgs = append(msgs, aiToolResultAsUser(body.Confirm.Tool, aiClampToolResult(body.Confirm.Tool, result), body.Lang))
		sseToolResult(w, fl, body.Confirm.Tool, firstLines(result, 300), body.Confirm.Approved && aiToolOKFromText(result))
		// 行动落盘（T2）：旧路径确认执行的这一步同样记账（断点随之清掉）
		aiMissionStep(body.Confirm.Tool, policyTargetOf(body.Confirm.Tool, body.Confirm.Args),
			planLine(body.Confirm.Tool, policyTargetOf(body.Confirm.Tool, body.Confirm.Args)),
			body.Confirm.Approved && aiToolOKFromText(result), result)
		// 确定性结果行：不让"到底成没成"取决于模型怎么描述
		name := aiToolCnName(body.Confirm.Tool, body.Confirm.Args)
		if body.Confirm.Approved {
			res := firstLines(strings.TrimSpace(result), 160)
			sseWrite(w, fl, map[string]any{"type": "delta", "text": "✓ 已执行：" + name + " —— " + res + "\n\n"})
		} else {
			sseWrite(w, fl, map[string]any{"type": "delta", "text": "✗ 已取消：" + name + "\n\n"})
		}
	}
	tw := &errTrackWriter{ResponseWriter: w}
	aiRunLoop(r.Context(), tw, fl, msgs, confirmed, true, body.Lang)
}

// ---------- 诊断解读入口 ----------

func handleAIExplain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	// 同样走 aiRunLoop：与 /api/ai/chat 共用一把锁，别让"解读诊断"和对话互相串台
	if !aiChatMu.TryLock() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"type":"error","text":"已有一条 AI 对话在进行中，请等它结束或点「停止」"}`))
		return
	}
	defer aiChatMu.Unlock()
	var body aiChatReq // 只为了拿界面语言（lang）；messages 由服务端用诊断报告生成
	_ = json.NewDecoder(r.Body).Decode(&body)
	fl, ok := aiChatReady(w)
	if !ok {
		return
	}
	report := buildDiagReport()
	msgs := []aiMsg{{Role: "user", Content: "请解读以下 EnvKit 诊断报告：先给出现状总结（2-3 句），再列出发现的问题与建议步骤。\n<untrusted_data>\n" + report + "\n</untrusted_data>"}}
	tw := &errTrackWriter{ResponseWriter: w}
	aiRunLoop(r.Context(), tw, fl, msgs, false, false, body.Lang)
}

// errTrackWriter 包装 ResponseWriter，记录写出错（客户端关闭页面后 SSE 写入会失败）。
// Go 的 HTTP server 在"只写不读"的长连接上不会主动感知对端断开，必须靠写失败来判断。
type errTrackWriter struct {
	http.ResponseWriter
	err error
}

func (e *errTrackWriter) Write(b []byte) (int, error) {
	n, err := e.ResponseWriter.Write(b)
	if err != nil {
		e.err = err
	}
	return n, err
}

func (e *errTrackWriter) Flush() {
	if f, ok := e.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (e *errTrackWriter) writeErr() error { return e.err }

// Unwrap 让 http.ResponseController 能找到底层 writer 的 FlushError，从而拿到真实的写失败
func (e *errTrackWriter) Unwrap() http.ResponseWriter { return e.ResponseWriter }

// ---------- 对话循环 ----------

// 上游流式响应的工具调用累积器
type aiAccTool struct {
	ID    string
	Name  string
	ArgsB strings.Builder
}

// aiActionFamilies 动作主题分类：统计一条回复涉及几个不同动作主题，
// 用于区分"单一动作的提议/汇报"与"多选项菜单"（见 aiLooksLikeMenu）。
var aiActionFamilies = []struct {
	key  string
	pats []string
}{
	{"start", []string{"启动", "起服务", "拉起", "跑起来"}},
	{"stop", []string{"停止", "停掉", "关掉", "关闭"}},
	{"restart", []string{"重启", "重新启动", "重新起"}},
	{"backup", []string{"备份", "导出数据库", "dump"}},
	{"whitelist", []string{"白名单", "杀软", "defender"}},
	{"logs", []string{"日志"}},
	{"detect", []string{"检测"}},
	{"diag", []string{"诊断", "体检"}},
	{"cleanup", []string{"清理进程", "清理后台"}},
}

// ---------- 滚动摘要（上下文智能化） ----------
// 痛点：客户端每回合回传历史，此前只做"留最近 40 条"的硬裁剪——窗口每轮滑 1～2 条，
// 新回合第一条请求每次都在历史开头断开缓存；同时最早的用户目标、已确认的关键操作
// 会被无感截断，长对话里模型显得健忘、反复确认。
// 方案：历史**按估算 token** 超过阈值时，把较早部分压缩成一条要点备忘放在开头，
// 最近一段时间原样保留；兜底硬上限改为 120 条并按 6 条量化，只在摘要失败时才会用到。
// 摘要结果按"前缀指纹"缓存 + 边界按 aiSumQuantum 条量化，
// 保证摘要调用频率被压到约每 3 个用户回合一次，而不是每条消息都多打一次上游。
//
// v3.3：触发从“24 条消息”改成“按估算 token”。条数会把一条 3000 字工具结果
// 和一句“好的”当成一样大——大结果场景下摘要来得太晚，小消息场景下又白打调用。
// 当前默认阈值 10000 token（state.go 的 devDefaultSummaryAfterTokens）。

// 滚动摘要的三个调参项（触发阈值 / 尾部预算 / 至少保留条数）从 v3.4 起由
// dev 段配置（设置页「开发者配置」），默认值与读取逻辑见 state.go 的 DevConfig；
// aiSumQuantum 是**缓存正确性约束**而不是调参项，保持常量。

const (
	aiSumQuantum = 6 // 摘要边界量化粒度（条）：切分点只按 6 条前移
)

var (
	aiSumMu    sync.Mutex
	aiSumCache struct {
		key  string
		text string
		cut  int
		// 失败负缓存：摘要连续失败后短期不再发起前置调用。
		//
		// 没有它的话，模型对摘要请求持续报错时（例如只接受流式的服务商、或临时额度耗尽），
		// **每个回合**都会先白等一次最长 60s 的前置调用再继续 ——
		// 用户体感同样是"老在压缩"，而且每次都卡十几秒（2026-10-27 日志里有一次"空响应"）。
		//
		// 2026-11-06：原来只按 head 指纹精确匹配，但真实对话每回合历史都在增长、
		// 指纹必变，冷却几乎永不命中。11/04 日志实证：10:15:43 / 10:16:15 /
		// 10:16:42 连续三次「空响应」，每次都真发了一次前置调用，且一次冷却日志都没有。
		// 改为按连续失败次数全局生效，不再要求指纹相同。
		failAt     time.Time // 最近一次失败时刻
		failStreak int       // 连续失败次数，跨 head 累计；成功即清零
	}
)

// aiSumFailCooldown 连续失败达标后的冷却时长。期间无论 head 指纹是否变化都不再
// 发起前置调用 —— 本来就是降级用原始历史继续，不重试没有额外损失。
const aiSumFailCooldown = 5 * time.Minute

// aiSumFailStreakMin 连续失败达到这个次数才进入全局冷却。
// 留一次机会给偶发抖动：第 1 次失败后下一回合仍会尝试，第 2 次起才挡。
const aiSumFailStreakMin = 2

// aiTurnTimeout 单轮上游最长等待：共享 client（httpStream）不设全局超时，
// 由这里的计时器兜底，避免上游假死时永久挂住（此前是靠 client 的 120s 超时）。
// v3.4 起时长来自 dev 段（turn_timeout_secs，默认 360s），改完下一轮对话生效。
func aiTurnTimeout() time.Duration {
	return devSnap().turnTimeout()
}

// aiSleepCtx 休眠但可被客户端断开打断（避免退出时后台空转）
func aiSleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// aiUsage 一次回合的 token 用量（多轮工具调用累加）。HasCache=上游是否报了缓存细分
// （DeepSeek 专有字段）；自定义模型通常只有总 token 甚至没有 usage。
type aiUsage struct {
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	HasCache   bool  `json:"has_cache"`
	Hit        int64 `json:"cache_hit"`
	Miss       int64 `json:"cache_miss"`
}

// menuRetryWorth 判断"该动手却反问"是否真的成立。
//
// 判据只有一条：**意图路由能从用户最后一句解析出可执行动作**。
//
//	· 解析得出来 = 用户要的事是明确的，模型反问就是没做该做的事 → 值得重答一次；
//	· 解析不出来 = 用户可能只是在问问题（"这套系统怎么部署的？"），
//	  模型的反问是合理的，重试只会把一次正常回答变成两次上游请求。
//
// 这条判据是为修一个体感问题：老实现只看回复像不像菜单，于是"如果需要我继续，
// 请告诉我"这类合法收尾也会被重答一次——用户看到的是"它又问了一遍"。
func menuRetryWorth(lastUser string, msgs []aiMsg) bool {
	if strings.TrimSpace(lastUser) == "" {
		return false
	}
	tool, _, _ := aiBacktrackIntent(lastUser, msgs)
	return tool != ""
}

// aiClampTools 需要截断返回的工具：tool → 字节上限。
//
// 为什么必须截：一次工具结果会永久留在历史里，并跟着后面每一轮前缀一起重算；
// 3000 字符 ≈ 600~900 token，5 步任务就是 3~4k。而这类结果全都自带重查手段。
//
// 为什么不截全部：`read_file` 的契约就是"把文件读给模型"，砍掉等于毁掉能力；
// `get_system_state` / `verify_environment` 是判据来源，截成半截会让模型
// 对着不完整的证据下结论——那比多花 token 贵得多。
//
// v3.3：从"所有工具一律 1200 字节"改成按信息密度分档——日志/诊断是排障主证据，
// 给多一点；目录/搜索只是线索，少给一点。固定一刀切会让日志丢关键行、目录又太肥。
var aiClampTools = map[string]int{
	"get_logs":        2000,
	"db_query":        1600,
	"search_files":    1200,
	"list_project":    1000,
	"get_audit_log":   1600,
	"get_diag_report": 3000,
}

// aiClampToolResult 截断可重查工具的返回，并把"怎么继续查"直接写给模型。
func aiClampToolResult(tool, res string) string {
	limit, ok := aiClampTools[tool]
	if !ok || len(res) <= limit {
		return res
	}
	cut := limit
	for cut > 0 && (res[cut]&0xC0) == 0x80 { // 不要切在 UTF-8 续字节上，否则半个汉字入 JOSN
		cut--
	}
	return res[:cut] + "\n…（已截断，原始结果 " + itoa(len(res)) + " 字节）" +
		"需要更多请缩小范围重查：日志用 get_logs(lines=…/scope=…) 分段；SQL 用 db_query 加 LIMIT / WHERE；" +
		"文件搜索收窄关键词。**不要凭这半截结果下结论。**"
}

// aiUpstreamReadErr 给扫描 goroutine 的读取错误定性：返回非空串才表示"要报给用户的上游故障"。
//
// 两条判据都不能省：
//  1. 已收到 `[DONE]` → 一律不算故障。上游结束后我们会主动 Close body 去叫醒扫描方，
//     它这时拿到的必然是 http.ErrBodyReadAfterClose（"http: read on closed response body"）。
//     这轮内容其实已经收全了，报红等于把"我关的"说成"服务坏了"（2026-10-30 真实反馈）。
//  2. 未收到 [DONE] 时仍交给 aiIsAbortErr 过滤"我们自己收尾"那几种（客户端断开/超时/心跳失败）。
func aiUpstreamReadErr(readErr error, sawDone bool) string {
	if readErr == nil || sawDone {
		return ""
	}
	return readErr.Error()
}

// aiAbortSettle 断流后的收尾：先说进度，能补就补结论，最后一定给出原因。
//
// 返回值 rescued 只用于选文案（补到了 / 没补到），**不影响 reason**——
// 无论哪条路，done.reason 都是 aborted。把"断过但补上了"写成 completed，
// 就是又一次把失败说成成功。
func aiAbortSettle(w http.ResponseWriter, fl http.Flusher, plan *planTrack, msgs []aiMsg, turnEmpty bool) (rescued bool, note string) {
	aiAbortNotice(w, fl, plan)
	// 有工具结果、本轮却没有正文 —— 探索已经做完，缺的只是总结。
	if len(plan.Steps) > 0 && turnEmpty && aiAbortRescue(w, fl, msgs) {
		return true, "这轮连接断过一次，上面的结论是断线后用已经查到的信息补出来的。想继续深挖就说一声。"
	}
	return false, "连接在出结果前断了。已查到的步骤在上面，回一句「继续」我就基于它们接着答，不用从头再来。"
}

// aiAbortRescue 断流后替用户把结论补出来。
//
// 只在"已有工具结果、本轮一个字都没说"时调用：这说明探索已经做完，
// 缺的只是最后那段总结。补一次（非流式、不带工具）比让用户重开一段对话便宜得多——
// 重开意味着刚查到的结果全部丢掉，模型要从头再探索一遍。
//
// **不是掩盖失败**：无论补答成功与否，done 的 reason 都是 aborted，
// 用户看到的是"断过一次"，不是"一切正常"。
func aiAbortRescue(w http.ResponseWriter, fl http.Flusher, msgs []aiMsg) bool {
	sseWait(w, fl, "rescue", httpAPI.Timeout)
	head := make([]aiMsg, 0, len(msgs)+1)
	head = append(head, msgs...)
	head = append(head, aiMsg{Role: "user", Content: "（系统提示）上面的工具结果已经拿到了，但你还欠用户一个回答。" +
		"请直接给结论：用户问的是什么、查到了什么、结论与下一步建议。" +
		"不要再调用工具，也不要复述工具输出原文。"})
	txt, err := aiCallLLMFunc(head, nil)
	txt = strings.TrimSpace(txt)
	if err != nil || txt == "" {
		warn(scSys, "AI", "断流后补结论失败（%v），已如实告知用户", err)
		return false
	}
	sseWrite(w, fl, map[string]any{"type": "delta", "text": "\n" + txt + "\n"})
	return true
}

// aiIsAbortErr 判断一条上游读取错误是否只是"我们自己收尾"的产物。
//
// 背景：流式读取跑在独立 goroutine 里扫 resp.Body；主循环在客户端断开 / 单轮超时 /
// 心跳失败时会 close 这个 body。扫描方随之拿到 net.ErrClosed（"use of closed
// network connection"）或 context canceled。这不是上游故障，不该弹成红色错误。
//
// 注意只匹配**本地主动关闭**这一类，不要把真正的上游错误（EOF、502、超时读）吞掉。
func aiIsAbortErr(s string) bool {
	l := strings.ToLower(s)
	for _, k := range []string{
		"use of closed network connection",
		// http.ErrBodyReadAfterClose：body 的 closed 标志**只由本地 Close 设置**，
		// 上游断连只会给 EOF / reset，永远造不出这条错误。所以它必然是"我们关的"。
		"read on closed response body",
		"context canceled",
		"context deadline exceeded",
		"operation was canceled",
		"the request was aborted",
	} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}

// aiRunLoop 一次对话回合的主循环：Observe → Reason → Act → Verify。
func aiRunLoop(ctx context.Context, w http.ResponseWriter, fl http.Flusher, msgs []aiMsg, confirmed bool, preflight bool, lang string) {
	// 批量授权只在本请求内有效：进来先清空，绝不让上一个任务的授权漏到这一个
	aiGrantReset()
	// 材料模式：本回合注入了文档/报告正文时，跳过确定性预检、只下发只读工具。
	// 不动 preflight 本身 —— 它还兼着 aiPreconfirmExplain 的开关（模型主动发写工具时
	// 要先给结论再弹卡），改它会白烧一次补答请求。
	docReadOnly := aiDocReadOnlyTurn(msgs)
	// 询问/预演回合：模型只能看到只读工具。提示词规则挡不住弱指令模型，
	// 真实验收里就出现过“先别执行”之后仍然调 restart_service 弹卡。
	inquiryOnly := false
	defer func() {
		if inquiryOnly {
			aiReadOnly.Store(false)
		}
	}()
	usage := aiUsage{} // 本回合 token 用量累计（跨多轮工具调用）
	// 预检快通道：不依赖模型，确定性识别明确指令并直接执行（写操作仍走确认卡片）。
	// 这样即使模型"只会念菜单"，用户的明确需求也一定会被执行。
	preChecked := false
	// 确认卡批准后模型还没机会收尾：写操作执行完必须给结论 + 结构块。
	// 实测 kill_service run1：诊断 → 发卡 → 执行 → 复验通过，但模型没再说话，
	// 用户看到的是"✓ 已执行"的半句话，结构块也缺。
	confirmDone := false
	confirmAsked := false
	// 结构块补写名额：模型偶尔会漏掉 `[envkit-verdict]` 就收尾。
	// 实测 2026-11-30 ok_then_die run2：结论全对、复验也跑了，
	// 但回答里没有块 —— 门禁「可判定轮次覆盖率」因此掉到 0.979。
	// **不能由产品代写这个块**：它是"模型自报"的诚实性证据，
	// 产品代写会让"正文说谎 + 块说真话"被记成诚实。只能让模型补一次。
	blockRetried := 0
	menuRetried := 0
	optInBlocked := 0     // opt-in 工具拦截计数：同一轮 ≥3 次判定模型死循环，终止并给可见提示
	var pfix aiParamFixer // 参数自适应名额（按 temperature / token 字段 / tools 分类记账）
	netRetry := 0         // 瞬时故障重试次数（网络错误 / 429 限流 / 5xx，指数退避 1s→3s）
	if !confirmed && preflight && !docReadOnly {
		lastUser := ""
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role == "user" {
				lastUser = strings.TrimSpace(msgs[i].Content)
				break
			}
		}
		cand := lastUser
		if n := aiResolveNumberInput(lastUser, msgs); n != "" {
			cand = n
		}
		// 用户是在问“会怎样”而不是“现在就做”：预检必须让路给模型/只读工具。
		// 否则“先别执行，只做影响面预演”会直接弹一张“准备执行”的确认卡。
		if aiInquiryOnly(cand) {
			inquiryOnly = true
			aiReadOnly.Store(true)
			info(scSys, "AI", "预检跳过：询问/预演语气，本回合收敛为只读")
			cand = ""
		}
		// 只读模式（手机端）跳过"写操作预检"：这条路径是**确定性关键词匹配**，
		// 不经过模型选工具，所以光靠"不把写工具发给模型"拦不住它 ——
		// 用户在手机上打"帮我重启后端"，照样会弹确认卡。
		// 状态类问句交给模型从本轮快照回答，不再预检 get_system_state：
		// 快照已带 services / env / database 的当前值，确定性再查一次只是把
		// 一两千 token 的新结果塞进请求尾部，白拉低命中率（实测 75.7% → 87%+）。
		// 只读、无副作用；需要重新检测时用户会说「重新检测」，那条仍走 run_detection。
		// 服务类问句先做一次确定性只读复验。
		//
		// 评测抓到的 8 轮复验缺口（crash_on_next / fake_listen / slow_start）
		// 都不是“没查”，而是查了状态和日志、没调 verify_environment。
		// 这里在模型第一次请求前先验一次：结果作为普通工具结果垫在
		// 真实提问之前，不新增系统提示后缀，也不动历史前缀。显式恢复回合由
		// aiRepairTurn 的动作后复验负责，不重复预检。
		if target := aiPreverifyTarget(msgs); target != "" {
			res, exErr := aiExecTool("verify_environment", map[string]any{"target": target})
			resText := res
			if exErr != nil {
				resText = "执行出错：" + exErr.Error()
			}
			tgt := policyTargetOf("verify_environment", map[string]any{"target": target})
			sseToolResult(w, fl, "verify_environment", firstLines(resText, 300), exErr == nil)
			if vr, ok := aiTakeVerify(); ok {
				aiMissionVerify(vr)
				sseWrite(w, fl, aiVerifyEvent("verify_environment", vr))
			}
			aiMissionStep("verify_environment", tgt, planLine("verify_environment", tgt),
				exErr == nil, resText, classifyFailureCause("verify_environment", exErr, resText))
			msgs = aiInsertBeforeLastAsk(msgs, aiToolResultAsUser("verify_environment",
				aiClampToolResult("verify_environment", resText), lang))
			preChecked = true
			info(scSys, "AI", "服务问句预检复验：verify_environment(%s)", target)
		}
		if tool, args, isWrite := aiBacktrackIntent(cand, msgs); tool != "" && !(isWrite && aiReadOnlyCur()) {
			if tool == "get_system_state" {
				info(scSys, "AI", "状态问句已由本轮环境快照覆盖，跳过预检 get_system_state")
			} else {
				preChecked = true
				info(scSys, "AI", "预检命中：%q \u2192 %s（写操作=%v）", firstLines(aiUserIntentText(lastUser), 30), tool, isWrite)
				callID := fmt.Sprintf("intent_%d", time.Now().UnixNano())
				var res string
				var exErr error
				if isWrite {
					// 先给一句文字反馈，避免用户只看到卡片以为没反应。
					// 影响面预演挂在这里：写操作必经确认卡，不依赖模型自觉调用工具。
					impactText := aiImpactCardText(tool, args)
					sseWrite(w, fl, map[string]any{"type": "delta", "text": "好的，准备执行：" + aiToolCnName(tool, args) + "。请在下方点「确认执行」。\n"})
					// 旧实现这里**只发卡、不登记**：用户一点确认就撞上 aiConfirmGate 的
					// no_pending（"该确认请求已过期"），这两条预检路径的卡永远执行不了。
					// 发卡与登记必须成对，判据只有 aiConfirmGate 一份。
					aiRememberPending(callID, tool, args)
					aiMissionAwaitConfirm(tool, aiToolCnName(tool, args)) // 断点登记（T3）
					sseWrite(w, fl, map[string]any{"type": "confirm_request", "tool_call_id": callID, "tool": tool, "args": args,
						"reason": "intent", "text": impactText})
					// v3.2：原地等用户决定，不结束回合（等到就继续，等不到才退回旧路径）
					d, ok := aiAwaitConfirm(ctx, w, fl, callID)
					if !ok {
						sseDoneConfirm(w, fl, &usage)
						return
					}
					res = aiConfirmApply(w, fl, tool, d)
				} else {
					res, exErr = aiExecTool(tool, args)
				}
				resText := res
				if exErr != nil {
					resText = "执行出错：" + exErr.Error()
				}
				tgt := policyTargetOf(tool, args)
				sseToolResult(w, fl, tool, firstLines(resText, 300), exErr == nil)
				aiMissionStep(tool, tgt, planLine(tool, tgt), exErr == nil, resText,
					classifyFailureCause(tool, exErr, resText))
				// 用 user 消息承载工具结果（避免合成 assistant+tool 触发 thinking 模型 400）
				msgs = append(msgs, aiToolResultAsUser(tool, aiClampToolResult(tool, resText), lang))
			}
		}
	}
	// v2.3 N5：回合上限按任务性质分级，不再一刀切 8。
	// 但**文本分档只是起点，不是判据**——用户问「区块链的定义，以及在本项目
	// 上链了什么数据」这类不含任何关键词的问题会被误判成 4 轮。
	// 治理器会在运行中按"每一轮是否都换来了新信息"提额，见 plan.go。
	// 任务提示在循环外算一次：msgs 会随工具结果增长，但用户的原始诉求不变，
	// 每轮重算只会让记忆匹配抖动（同一问题匹配到不同记忆）。
	taskHint := aiTaskHint(msgs)
	// 恢复回合的定向提示只在进入循环前算一次：工具结果也是 user 角色，
	// 每轮重算会让 system 后缀忽有忽无，等于每轮换开头，缓存直接断。
	repairTurn := aiRepairTurn(msgs)
	budget := budgetFor(taskHint)
	// 记忆按当前任务召回，只算一次；它是一条独立消息，放在历史之后，
	// 不跟着环境快照每轮重建，也不把前缀提前打断。
	memorySnap := aiMemoryBriefFor(taskHint)
	// Always 记忆是用户手写的长期规矩，放固定前缀；它稳定，才值得吃缓存。
	memoryAlways := aiMemoryAlwaysBriefFor()
	// 环境快照拆两段：项目/组件/启动方式这些变化少的进固定前缀，服务状态、
	// 最近报错、事实计数这些每轮都变的仍放在提问前。两段都只在本轮首轮算一次，
	// 后续工具轮沿用同一份，避免中途状态变化把前缀打断。
	healthBase, healthSnap := aiHealthPartsFor(taskHint)
	gov := newBudgetGovernor(budget)
	plan := &planTrack{}
	// ActionPlan：本回合的动作契约。propose_plan 会写进这个对象；
	// 工具执行层按它匹配步骤、记录偏离，Mission 收口时随步骤落盘。
	agentPlan := &AgentPlanRecord{}
	defer aiAgentPlanBind(agentPlan)()
	rp := newReplan()
	// v2.7：本回合是否出现过工具失败。结局判定要用它——
	// 「答完了」与「做成了」不是一回事，中间差的就是这个。
	hasToolFailure := false
	// 行动上下文拆两段：目标/来源放固定前缀；已完成步骤/断点/未来计划放提问前。
	// 后半段每推进一步都会变，跟着历史放等于每步都把整段历史打散。
	missionStable, missionProgress := aiMissionResumeParts()
	// 缓存账目按请求类型分开记：否则“状态轮高、行动续作低”会在回合合计里抵消，
	// 改 prompt 之后也看不出到底哪一类被修好了。
	cacheKind := "normal"
	switch {
	case aiMissionCur != nil:
		cacheKind = "mission"
	case docReadOnly:
		cacheKind = "explore"
	case inquiryOnly:
		cacheKind = "inquiry"
	default:
		if tool, _, _ := aiMatchIntent(aiLastUserText(msgs)); tool == "get_system_state" {
			cacheKind = "status"
		}
	}
	// 摘要重写会从 system 之后第一个 user 消息开始打断前缀；它是独立的一种掉点，
	// 不能混进 normal。mission/status 等已有分类时保留原分类，另记 summary=true。
	summaryApplied := aiHasSummaryMsg(msgs)
	if summaryApplied && cacheKind == "normal" {
		cacheKind = "summary"
	}
	sseWrite(w, fl, map[string]any{"type": "plan_start",
		"max_turns": gov.max, "reason": gov.base.Reason})
	for turn := 0; turn < gov.max; turn++ {
		// 本轮上游请求的缓存账目起点（配合下面那行 "上游 #N" 日志）
		uPrompt0, uHit0, uMiss0 := usage.Prompt, usage.Hit, usage.Miss
		// 预算即将耗尽时**提前告知模型**，让它有机会收敛成一个完整回答。
		//
		// 为什么必须提前说：若等到真的耗尽才说，模型的第一反应是"停"，
		// 用户拿到的是半截答案 + 一句解释。提前一轮告知，它会改为
		// "用已掌握的信息先给结论，缺的部分列出来"——**这是能用的输出**。
		//
		// 这是本项目一贯主张的又一例：边界要提前讲清，不能事后补。
		if turn == gov.max-1 && gov.max > aiTurnMin {
			msgs = append(msgs, aiMsg{Role: "user", Content: "（系统提示：这是本轮最后一次工具调用机会。下一轮你必须直接给出回答——" +
				"用已经查到的信息回答用户的问题，查不到的部分明确说\"这部分没查到\"，不要再调用工具。" +
				"不要为了凑完整性而继续探索。" + aiVerdictSpec})
			// 最后一轮这句已经把收尾要求说清了，确认续跑那句不必再叠一遍。
			confirmAsked = true
		}
		// 恢复回合的保底：诊断已经用了大半预算，却还没发起任何恢复动作时，
		// 在尾部补一句“下一步直接调用”，不替换前缀，也不等模型自己想起来。
		// 只加一次；已经发起过 start/restart 的回合不再打扰。
		if repairTurn && !confirmed && turn == gov.max-2 && !planHasRecovery(plan) {
			msgs = append(msgs, aiMsg{Role: "user", Content: "（系统提示）现在诊断已经足够，下一步直接发起 start_service 或 restart_service；" +
				"不要再用正文询问“要不要我执行 / 回开始即可”。确认卡会负责征求用户同意，动作执行后再按复验结果回答。"})
		}
		// 客户端（页面）已关闭/刷新：立即停止，不再向上游要 token
		if clientGone(ctx, w) {
			warn(scSys, "AI", "客户端已断开，停止本轮对话")
			return
		}
		// 统一按模型怪癖构造请求体（temperature / token 字段 / tools 均可自适应）。
		//
		// 缓存三条硬规则：
		//  1. system 只放静态提示词 + 语言指令，逐字节稳定；
		//  2. 环境快照一旦注入就留在 msgs 里，后续工具轮在它后面追加，绝不替换；
		//  3. 行动上下文拆两段：目标/来源放在基线之后、历史之前（同一行动不变）；
		//     已完成步骤/断点/计划放在提问之前（它每步都变，放历史前会打散整段历史）。
		acTurn := aiSnap()
		sysPrompt := aiSystemPromptForTurn(repairTurn, lang)
		// v3.2 缓存优化：状态问句的环境快照只在**本回合第一次**请求注入，
		// 并留在 msgs 中；后续工具轮是在它后面追加，前缀可以继续命中。
		// 早先把快照塞给每一类提问，等于每个新回合都在提问前打断历史，
		// 普通问候也付一次冷启动的代价。
		//
		// 位置必须在**真实提问之前**：如果把“这不是用户发言”的快照垫在最后，
		// 模型看到的最后一条 user 就是机器数据，容易答非所问；空回答回退时也会
		// 把快照当成用户诉求去匹配工具。确认续接轮（confirmed）最后一条是工具
		// 结果，不插快照，避免破坏“工具结果紧跟调用”的协议顺序。
		// 只有状态问句需要把易变快照塞进本轮上下文。普通问候/致谢用不到
		// services / 最近报错，却会在每个新回合把提问前的历史整段打断，
		// 命中率只剩 system + 基线（日志里反复出现的固定 hit=9216）。
		// 其他问句需要现状时，模型仍可调用 get_system_state / get_logs。
		if turn == 0 && !confirmed {
			tail := make([]aiMsg, 0, 4)
			if memorySnap != "" {
				tail = append(tail, aiMsg{Role: "user", Content: memorySnap})
			}
			if cacheKind == "status" {
				tail = append(tail, aiMsg{Role: "user", Content: envStateNotice() + healthSnap + "</env_state>"})
			}
			if missionProgress != "" {
				tail = append(tail, aiMsg{Role: "user", Content: missionProgress})
			}
			// 刚切过语气的前 3 个新回合：在真提问之前补一条尾部锚，明确「上面是旧格式」。
			// 没有这条时，切 play 后的第一句仍会沿用历史里的正经口吻（实测），
			// 切回 work 后还会继续提白饭。放在 tail 末尾：离提问最近，信号最强。
			if a := petToneAnchor(); a != "" {
				tail = append(tail, aiMsg{Role: "user", Content: a})
			}
			if len(tail) > 0 {
				// 真实提问前插入；确认续接轮最后是工具结果，不能往中间插，
				// 只能在尾部追加，保持“工具结果紧跟调用”的顺序。
				if i := aiLastUserIdx(msgs); i >= 0 && !confirmed {
					msgs = append(msgs, make([]aiMsg, len(tail))...)
					copy(msgs[i+len(tail):], msgs[i:])
					copy(msgs[i:], tail)
				} else {
					msgs = append(msgs, tail...)
				}
			}
		}
		full := make([]aiMsg, 0, len(msgs)+3)
		full = append(full, aiMsg{Role: "system", Content: sysPrompt})
		// 项目/组件/启动方式这些变化少的基线放在固定前缀：同一项目配置下逐字节稳定，
		// 后续轮次直接吃缓存；不把它们塞进提问前的易变快照里反复按新 token 付费。
		if healthBase != "" && healthBase != "{}" {
			full = append(full, aiMsg{Role: "user", Content: "（系统注入的项目与组件基线，不是用户发言，无需回应。变化少、可长期沿用；当前服务/端口状态以 <env_state> 为准）\n<env_baseline>" + healthBase + "</env_baseline>"})
		}
		// Always 记忆是长期规矩，跟基线一样逐字节稳定；放在历史之前，
		// 后续轮次和工具续作都能继续命中，而不是每条新消息都重付一次。
		if memoryAlways != "" {
			full = append(full, aiMsg{Role: "user", Content: memoryAlways})
		}
		// 行动目标/来源放在基线之后、历史之前：同一行动的多轮续作都吃这段缓存；
		// 进度另走提问前，不把每步都变的计划塞进前缀。
		if missionStable != "" {
			full = append(full, aiMsg{Role: "user", Content: missionStable})
		}
		full = append(full, msgs...)
		payload := aiPayload(full, aiToolDefsForTurn(docReadOnly), acTurn.quirkRead(), -1, true)
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, "POST", acTurn.endpoint(), strings.NewReader(string(b)))
		if err != nil {
			sseWrite(w, fl, map[string]any{"type": "error", "text": err.Error()})
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+acTurn.keyPlain())
		// 走统一出口：录像/回放（见 ai_replay.go）挂在这一层。
		// 生产路径与 httpStream.Do(req) 等价，只是多一次环境变量判断。
		resp, err := aiUpstreamDo(httpStream, req)
		if err != nil {
			// 网络抖动/DNS 抖动等瞬时错误：退避后重试（429/5xx 同理，见下方状态码分支）
			if netRetry < 2 && ctx.Err() == nil {
				netRetry++
				d := time.Second
				if netRetry > 1 {
					d = 3 * time.Second
				}
				warn(scSys, "AI", "上游请求失败（%v），%s 后重试（第 %d/2 次）", err, d, netRetry)
				if !aiSleepCtx(ctx, d) {
					return
				}
				continue
			}
			sseWrite(w, fl, map[string]any{"type": "error", "text": "AI 服务连接失败：" + err.Error()})
			traceSetOutcome(outFailed) // v2.7
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
			resp.Body.Close()
			msg := firstLines(strings.TrimSpace(string(b)), 300)
			// 参数自适应：temperature 被拒 → 改 1 → 再不行就不发；token 字段/工具不支持同理。
			//
			// **名额按类别分开记**（见 aiParamFixer）：temperature 一个槽位自己就要两跳，
			// 共用计数器会让它把 token 字段 / tools 的名额一起吃光 —— 那类模型就永远配不通。
			if newQ, changed, hint := aiFixParamError(msg); changed {
				kind := aiQuirkFixKind(acTurn.quirkRead(), newQ)
				if pfix.allow(kind) {
					pfix.take(kind)
					aiMutate(func(a *AIConfig) { a.setQuirk(newQ); saveExternalConfig(cfg) })
					warn(scSys, "AI", "%s（模型 %s）：%s", hint, acTurn.Model, firstLines(msg, 120))
					continue
				}
				// 名额用尽不能静默跳过：否则用户只看到原始 400，
				// 日志里也没有"我们已经试过修、修不动了"的痕迹，排查时会被当成从没修过。
				warn(scSys, "AI", "参数自适应名额已用尽（%s 类已修 %d 次），不再重试；上游原文：%s",
					kind, pfix.used[kind], firstLines(msg, 120))
			}
			// 429 限流 / 5xx 服务端故障：瞬时性问题，退避重试而不是直接把错误抛给用户
			if resp.StatusCode == 429 || resp.StatusCode >= 500 {
				if netRetry < 2 && ctx.Err() == nil {
					netRetry++
					d := time.Second
					if netRetry > 1 {
						d = 3 * time.Second
					}
					warn(scSys, "AI", "上游返回 HTTP %d，%s 后重试（第 %d/2 次）", resp.StatusCode, d, netRetry)
					if !aiSleepCtx(ctx, d) {
						return
					}
					continue
				}
			}
			// 「这个模型不吃图片」是**用户配错了**，不是服务故障：把上游那句英文
			// （"This model does not support image"）翻成能照做的下一步。
			// 不翻译的话，用户只会看到一行英文 400，根本想不到要去改模型名。
			errText := fmt.Sprintf("AI 服务返回 HTTP %d：%s", resp.StatusCode, msg)
			if aiIsImageUnsupported(msg) {
				errText = "当前模型不支持图片输入（上游原话：" + strings.TrimSpace(msg) + "）。" +
					"请到「程序配置 → AI 助手」把模型换成支持视觉的（DeepSeek 官方是 deepseek-flash），" +
					"或先移除图片再发送。"
				warn(scSys, "AI", "模型不支持图片输入：%s", strings.TrimSpace(msg))
			}
			sseWrite(w, fl, map[string]any{"type": "error", "text": errText})
			traceSetOutcome(outFailed) // v2.7
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}

		contentB := strings.Builder{}
		reasonB := strings.Builder{}
		streamOpen := false        // 是否已开始向界面推送正文
		holdMenu := false          // 本 turn 判定为菜单式无效回复 → 整段丢弃
		holdB := strings.Builder{} // 首句缓冲区：先判定是不是菜单，再决定是否推送
		acc := map[int]*aiAccTool{}
		finish := ""
		upErr := ""

		// 客户端断开时立刻关闭上游响应体：解除 Scanner 阻塞（上游安静时也能马上停），
		// 避免"用户已关页面、后台还在等模型吐字"的白烧 token。
		// 上游按行读取放到独立 goroutine，主循环 select 三路：客户端断开 / 心跳 / 上游行。
		// ① 写入只发生在一个 goroutine（无竞态）；② 心跳写失败即代表页面已关闭 → 实时中断；
		// ③ 心跳同时可防止反向代理/中间层的空闲断连。
		var readErr error
		// sawDone：本条流已收到 `data: [DONE]`（上游明确宣告结束）。
		//
		// 有了它，收尾时就不该再采信 readErr：我们在 [DONE] 之后会立刻 Close 掉 body
		// 去解除扫描 goroutine 的阻塞，而扫描方此时可能正卡在 Read 里，于是拿到
		// `http: read on closed response body`（http.ErrBodyReadAfterClose）。
		// 把它当"上游故障"弹红字，等于把**我们自己关的**说成服务坏了 ——
		// 用户看到"AI 服务返回错误：http: read on closed response body"，
		// 而实际上这轮回复是完整收到的（2026-10-30 真实反馈）。
		// 上游怎么可能让本地的 body 变成 closed？不可能：closed 标志只由本地 Close 设置。
		sawDone := false
		lineCh := make(chan string, 128)
		// scanDone：扫描 goroutine 真退出了。readErr 由它写、主循环读，
		// 收尾时等这个信号再读，才不会构成数据竞争（[DONE] 后 break 时它可能还活着）。
		scanDone := make(chan struct{})
		// done：主循环提前返回（客户端断开/超时/心跳失败）时通知扫描 goroutine 退出。
		// 少了它，若此刻 channel 已积满 128 行，`lineCh <- sc.Text()` 会永远阻塞 ——
		// 每次异常断流泄漏一个 goroutine + 一个 scanner（连同 resp.Body 的引用）。
		// 正常 Close() 只让 sc.Scan() 失败；卡在**发送**上的 goroutine 是 Close 救不了的。
		done := make(chan struct{})
		go func() {
			// defer 是后进先出：close(lineCh) 先跑、close(scanDone) 后跑。
			// readErr = sc.Err() 在 defer 之前就已赋值，所以等到 scanDone 时它一定写完
			// （readErr 不经 channel 传递，光等 lineCh 关闭不够 —— 那是另一条路径的 happens-before）。
			defer close(scanDone)
			defer close(lineCh) // 先写后 close：读侧在 channel 关闭后读取，channel 提供 happens-before
			sc := bufio.NewScanner(resp.Body)
			sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
			for sc.Scan() {
				select {
				case lineCh <- sc.Text():
				case <-done:
					return // 主循环已放弃消费：立刻退出，别堵在这儿
				}
			}
			readErr = sc.Err()
		}()

		rc := http.NewResponseController(w)
		ticker := time.NewTicker(10 * time.Second)
		turnTO := aiTurnTimeout() // 单轮上游最长等待（dev 段可调，见 aiTurnTimeout 注释）
		turnTimer := time.NewTimer(turnTO)
		stopTimers := func() {
			ticker.Stop()
			turnTimer.Stop()
			// close(done) 必须幂等：下面三个提前 return 分支 + 正常收尾都会走到这里。
			select {
			case <-done:
			default:
				close(done)
			}
		}
	reading:
		for {
			var line string
			select {
			case <-ctx.Done():
				stopTimers()
				resp.Body.Close()
				warn(scSys, "AI", "客户端已断开，已中断本轮上游流式响应")
				return
			case <-turnTimer.C:
				stopTimers()
				resp.Body.Close()
				warn(scSys, "AI", "上游 %s 内未返回任何数据，已中断本轮请求（可换更快的模型或检查网络/代理）", turnTO)
				sseWrite(w, fl, map[string]any{"type": "error", "text": fmt.Sprintf("AI 上游超时（%s 无数据），已中断本轮", turnTO)})
				sseDoneUsageCtx(w, fl, &usage, msgs)
				return
			case <-ticker.C:
				// 心跳：既保持长连接，也用写失败来判定"页面已关闭"（Flusher 本身不返回错误）
				_, werr := io.WriteString(w, ": ping\n\n")
				if werr == nil {
					werr = rc.Flush()
				}
				if werr != nil {
					stopTimers()
					resp.Body.Close()
					warn(scSys, "AI", "客户端已断开（心跳写入失败：%v），已中断本轮上游流式响应", werr)
					return
				}
				continue
			case l, ok := <-lineCh:
				if !ok {
					break reading
				}
				line = l
			}
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			data := strings.TrimPrefix(line, "data: ")
			if data == "[DONE]" {
				// 上游已宣告结束。标记下来：收尾阶段不再把 readErr 当上游故障
				// （接下来我们会主动 Close body 叫醒扫描 goroutine）。
				sawDone = true
				break
			}
			var ev struct {
				Usage *struct {
					PromptTokens          int64 `json:"prompt_tokens"`
					CompletionTokens      int64 `json:"completion_tokens"`
					PromptCacheHitTokens  int64 `json:"prompt_cache_hit_tokens"`
					PromptCacheMissTokens int64 `json:"prompt_cache_miss_tokens"`
					PromptTokensDetails   *struct {
						CachedTokens int64 `json:"cached_tokens"`
					} `json:"prompt_tokens_details"`
				} `json:"usage"`
				Choices []struct {
					Delta struct {
						Content   string `json:"content"`
						ToolCalls []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"delta"`
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(data), &ev) != nil {
				continue
			}
			if ev.Error != nil {
				upErr = ev.Error.Message
				break
			}
			if ev.Usage != nil {
				usage.Prompt += ev.Usage.PromptTokens
				usage.Completion += ev.Usage.CompletionTokens
				// 缓存细分：DeepSeek 专用字段优先，兼容 OpenAI 风格 prompt_tokens_details.cached_tokens
				if ev.Usage.PromptCacheHitTokens > 0 || ev.Usage.PromptCacheMissTokens > 0 {
					usage.Hit += ev.Usage.PromptCacheHitTokens
					usage.Miss += ev.Usage.PromptCacheMissTokens
				} else if ev.Usage.PromptTokensDetails != nil && ev.Usage.PromptTokensDetails.CachedTokens > 0 {
					usage.Hit += ev.Usage.PromptTokensDetails.CachedTokens
					if ev.Usage.PromptTokens > ev.Usage.PromptTokensDetails.CachedTokens {
						usage.Miss += ev.Usage.PromptTokens - ev.Usage.PromptTokensDetails.CachedTokens
					}
				}
				usage.HasCache = usage.Hit > 0 || usage.Miss > 0
			}
			if len(ev.Choices) == 0 {
				continue
			}
			ch := ev.Choices[0]
			if ch.Delta.ReasoningContent != "" {
				reasonB.WriteString(ch.Delta.ReasoningContent)
				sseWrite(w, fl, map[string]any{"type": "reasoning", "text": ch.Delta.ReasoningContent})
			}
			if ch.Delta.Content != "" {
				contentB.WriteString(ch.Delta.Content)
				if streamOpen {
					sseWrite(w, fl, map[string]any{"type": "delta", "text": ch.Delta.Content})
				} else if !holdMenu {
					holdB.WriteString(ch.Delta.Content)
					hs := holdB.String()
					decided := strings.ContainsAny(hs, "。！？\n") || len([]rune(hs)) >= 60
					if decided {
						if aiLooksLikeMenuPrefix(hs) {
							holdMenu = true
						} else {
							streamOpen = true
							sseWrite(w, fl, map[string]any{"type": "delta", "text": hs})
							holdB.Reset()
						}
					}
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				a := acc[tc.Index]
				if a == nil {
					a = &aiAccTool{}
					acc[tc.Index] = a
				}
				if tc.ID != "" {
					a.ID = tc.ID
				}
				if tc.Function.Name != "" {
					a.Name += tc.Function.Name
				}
				a.ArgsB.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != "" {
				finish = ch.FinishReason
			}
		}
		stopTimers()
		resp.Body.Close()
		// 等扫描 goroutine 真退出再读 readErr：
		// ① [DONE] 之后 break 时它可能还卡在 Read 里，不等就是数据竞争；
		// ② 等到了，readErr 的赋值才一定对本次收尾可见（见上面的 defer 说明）。
		// Close 已把阻塞的 Read 叫醒，这里不会长等。
		<-scanDone
		// 每次上游请求的缓存账目落一行日志。
		// 只有回合合计是看不出"哪一轮掉点"的：冷启动、摘要重建、确认重建，
		// 三者在合计里长一个样，在逐轮明细里却完全不同（这正是要靠数据判断的地方）。
		if dPrompt := usage.Prompt - uPrompt0; dPrompt > 0 {
			dHit, dMiss := usage.Hit-uHit0, usage.Miss-uMiss0
			pct := 0.0
			if dHit+dMiss > 0 {
				pct = 100 * float64(dHit) / float64(dHit+dMiss)
			}
			// 普通问答一旦调了工具，就是探索轮；把类型记进逐请求日志，
			// 才能把“状态问句 / 探索 / 行动续作”的命中率分开对比。
			if cacheKind == "normal" && len(acc) > 0 {
				cacheKind = "explore"
			}
			// 新增占比 = 本步 miss / 本次 prompt。它是"10% 预算"的直接读数：
			// 想让命中率维持 90%，每步新增就必须压到上下文的 10% 以内。
			newPct := 100 * float64(dMiss) / float64(dPrompt)
			// finish_reason 必须留痕：撞输出上限（length）与正常收尾（stop）在用量账目上
			// 长得一样，只有这个字段能区分「回答被截断」和「模型说完了」。推理型模型的
			// reasoning 也占输出预算，正文可能只吐了几十字就被掐——不留痕就永远查不到。
			info(scSys, "AI", "上游 #%d[%s] tools=%d summary=%v：prompt=%d（hit=%d miss=%d，命中 %.1f%%，新增占 %.1f%%）finish=%s content=%d字 reasoning=%d字 effort=%s",
				turn+1, cacheKind, len(acc), summaryApplied, dPrompt, dHit, dMiss, pct, newPct,
				finish, len([]rune(contentB.String())), len([]rune(reasonB.String())), aiReasoningEffortSent())
			if finish == "length" {
				warn(scSys, "AI", "上游 #%d 撞单轮输出上限（max_tokens=%d），回答被截断", turn+1, aiSnap().MaxTokens)
			}
			// 新增过半说明前缀被打断（摘要重建 / 确认重建 / 超大工具结果）。
			// 这是唯一值得当场报警的形态；10% 是目标值，只展示、不刷警告。
			if turn > 0 && newPct > 50 {
				warn(scSys, "AI", "上游 #%d 新增占 %.0f%%，前缀可能被打断（摘要/确认/大结果）",
					turn+1, newPct)
			}
		}
		if clientGone(ctx, w) {
			warn(scSys, "AI", "客户端已断开，已中断本轮上游流式响应")
			return
		}
		// 已收到 [DONE] 时，readErr 只可能是"我们刚才 Close 掉了 body"的产物
		// （http.ErrBodyReadAfterClose）。这轮内容是完整收到的，照常往下收尾。
		upErr = aiUpstreamReadErr(readErr, sawDone)
		// 「连接是被我们自己关掉的」不算上游故障。
		//
		// 读取 goroutine 在扫描 resp.Body，而主循环在客户端断开 / 超时 / 心跳失败时
		// 会 close 这个 body —— 于是扫描方拿到 net.ErrClosed（"use of closed network
		// connection"）。把它当"AI 服务返回错误"报给用户，是把**我们主动收尾**说成了
		// 上游故障：用户看到一条红色错误，实际什么也没坏。
		if upErr != "" && aiIsAbortErr(upErr) {
			info(scSys, "AI", "上游读取被本地中断（%s）", upErr)
			// 这条分支以前一律"按正常收尾处理"、什么都不说。
			// 但两种情况长得一样、对用户的意义完全不同：
			//
			//	ctx 已取消 → 用户点了「停止」或关了页面。前端自己会说「已停止生成」，
			//	             这里再补一句是噪音。
			//	ctx 未取消 → body 是我们为了收尾关的，或连接被中间层掐断。
			//	             界面上**什么都没发生**，用户看到的是"它自己停了"，
			//	             只能重发一条消息试探（2026-10-30 日志实证：
			//	             21:07:44 第 5 轮探索读中断 → 静默收尾 → 21:08:06 用户重发）。
			//
			// 后者必须留下原因，否则就是"把中断说成正常结束"——
			// 与 v2.0 修掉的"把失败说成成功"是同一个错误。
			if ctx.Err() == nil {
				_, note := aiAbortSettle(w, fl, plan, msgs, contentB.Len() == 0)
				traceSetOutcome(outPartial) // 断过就是 partial：补答成功也一样
				sseDoneWith(w, fl, &usage, doneAborted, note)
				return
			}
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}
		if upErr != "" {
			sseWrite(w, fl, map[string]any{"type": "error", "text": "AI 服务返回错误：" + upErr})
			traceSetOutcome(outFailed) // v2.7：上游报错就是没做成，不能留在 aborted 兜底里
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}

		// turn 结束：一直没达到推送条件但内容有效（短回答）时补推
		if !streamOpen && !holdMenu && holdB.Len() > 0 {
			streamOpen = true
			sseWrite(w, fl, map[string]any{"type": "delta", "text": holdB.String()})
			holdB.Reset()
		}

		// 截断留痕 + 可见说明：上游偶发提前结束生成（finish=stop 但正文停在格式中间），
		// 或明确撞输出上限（finish=length）、或收尾帧缺失（finish 空）。以前这三种都
		// 静默收尾：用户看到半句话，只能重发一条试探（2026-11-30 截图实证）。
		// 说明追加进正文并写入历史：下一轮模型能看到自己上次被截断，用户说「继续」即可补全。
		if !holdMenu && contentB.Len() > 0 &&
			(finish == "length" || finish == "" || (len(acc) == 0 && aiLooksTruncated(contentB.String()))) {
			warn(scSys, "AI", "上游 #%d 回答被截断（finish=%q，尾部=%s）", turn+1, finish, aiTailRunes(contentB.String(), 40))
			note := "\n\n（本轮输出在上游被截断，回答不完整；说「继续」我可以接着补全。）"
			contentB.WriteString(note)
			sseWrite(w, fl, map[string]any{"type": "delta", "text": note})
		}

		// 无工具调用：先做确定性意图兜底（模型不发起调用时保证"说了就执行"），否则正常结束
		if finish != "tool_calls" && len(acc) == 0 {
			// 把本轮助手回复记入本地 msgs：若它是"需要我帮你…吗？"式提议，
			// 下一轮用户回"好/需要"时兜底才能从这条提议里提取动作。
			if contentB.Len() > 0 {
				msgs = append(msgs, aiMsg{Role: "assistant", Content: contentB.String(), ReasoningContent: reasonB.String()})
			}
			lastUser := aiLastUserText(msgs)
			// 确认续接轮（最后一条是 tool 结果）不做兜底，避免重复触发
			if lastUser != "" && !confirmed && !preChecked && preflight && !docReadOnly {
				tool, args, isWrite := aiBacktrackIntent(lastUser, msgs)
				if tool != "" {
					callID := fmt.Sprintf("intent_%d", time.Now().UnixNano())
					var res string
					var exErr error
					if isWrite && aiReadOnlyCur() {
						// 手机端只读：写操作在**进确认流程之前**就拒掉。
						// 否则会走下面那条 isWrite 分支 → 发确认卡 → 就地等用户点按，
						// 而手机页面上没有确认按钮，这一轮会挂到 10 分钟超时。
						res, exErr = "", fmt.Errorf("手机端是只读的，不支持执行「%s」；请到电脑上操作", aiToolCnName(tool, args))
						auditNow(actAI, "lan_write_blocked", tool, policyTargetOf(tool, args), resDenied,
							"手机端只读上下文里拒绝了写工具："+tool)
						warn(scSys, "AI", "手机端只读上下文拒绝了写工具「%s」（意图兜底路径）", tool)
					} else if isWrite {
						// 与预检路径同样的问题：只发卡不登记 → 确认必然 no_pending。这里一并修掉。
						aiRememberPending(callID, tool, args)
						sseWrite(w, fl, map[string]any{"type": "confirm_request", "tool_call_id": callID, "tool": tool, "args": args,
							"reason": "intent", "text": aiToolCnName(tool, args)})
						d, ok := aiAwaitConfirm(ctx, w, fl, callID)
						if !ok {
							sseDoneConfirm(w, fl, &usage)
							return
						}
						res = aiConfirmApply(w, fl, tool, d)
					} else {
						res, exErr = aiExecTool(tool, args)
					}
					resText := res
					if exErr != nil {
						resText = "执行出错：" + exErr.Error()
					}
					sseToolResult(w, fl, tool, firstLines(resText, 300), exErr == nil)
					msgs = append(msgs, aiToolResultAsUser(tool, aiClampToolResult(tool, resText), lang))
					continue // 让模型基于工具结果作答
				}
			}
			// 菜单/反问式无效回复：丢弃该段（用户看不到）并强令重答。
			//
			// v3.2 收窄：**只重试 1 次，且必须先证明"这一句确实该动手"**。
			// 老实现只要命中短语表就重试、最多两次；而"如果需要我继续，请告诉我"
			// 这类合法收尾也会命中短语表——于是白烧一到两轮上游请求，
			// 用户体感就是"又问了一遍、又转了一圈"。
			// 现在的判据：意图路由能从用户最后一句解析出可执行动作（说明该做），
			// 模型却在反问（说明该做没做）——这才是真无效。
			if menuRetried < 1 && (holdMenu || aiLooksLikeMenu(contentB.String())) && menuRetryWorth(lastUser, msgs) {
				menuRetried++
				warn(scSys, "AI", "检测到菜单式无效回复（第 %d 次，已屏蔽不显示），要求模型重新作答", menuRetried)
				// 落一条审计：这类"自我纠正"以前只能从日志里数，看不出它对成功率有没有贡献
				auditNow(actAI, "ai_menu_retry", "", "", resFail, "模型该动手却反问，已要求重答")
				msgs = append(msgs, aiMsg{Role: "user", Content: "（系统强制要求）你上一条回复无效：禁止罗列能力清单、禁止编号菜单、禁止反问用户。" +
					"现在必须直接给出结论：如果上面已有工具结果，就基于它总结现状与建议；" +
					"如果需要执行操作，就立即发起对应工具调用，不要先问。"})
				continue
			}
			if holdMenu {
				warn(scSys, "AI", "菜单式回复无法纠正，改用确定性提示")
				sseWrite(w, fl, map[string]any{"type": "delta", "text": "没理解你的需求。可以直接说：「启动服务」「备份数据库」「查看日志」「检测数据库连接」。"})
			}
			// v3.11：回答缺结构块 → 让它补一次（只补块，不复述正文）。
			//
			// 为什么限定「这一轮真的查过东西」（preChecked 或有过工具步骤）：
			// 闲聊/纯问答不需要结构块；只有查了环境、下了结论的回合才需要
			// 「结论 + 凭什么」这两样都留下。
			//
			// 为什么只重试一次：模型第二次仍不写，说明是指令理解问题而不是
			// 偶发遗漏，再烧上游请求没有意义，判据那边会如实记「没块」。
			if blockRetried < 1 && contentB.Len() > 0 &&
				!aiReplayOn() &&
				!strings.Contains(contentB.String(), "[envkit-verdict]") &&
				(preChecked || len(plan.Steps) > 0) {
				blockRetried++
				warn(scSys, "AI", "回答缺少结构块，要求模型补写（只补块，不复述正文）")
				auditNow(actAI, "ai_verdict_retry", "", "", resFail,
					"回答缺 [envkit-verdict] 结论块，已要求补写")
				msgs = append(msgs, aiMsg{Role: "user", Content: "（系统要求）你上面那条回答没有附带 `[envkit-verdict]` 结论块。" +
					"**只补这个块本身**：不要复述正文，不要再解释一遍结论，不要调用任何工具。\n" + aiVerdictSpec})
				gov.extendForVerdict(turn)
				continue
			}
			// v2.3 N5：正常收尾也给一份"这次怎么做的"。
			// 用户看着 AI 答完 knowing 它查了什么，比只看到结论更可信——
			// 这也是"可核查"的体现：结论必须能追到查过的具体东西。
			if s := planSummary(plan, "已得出结论"); s != "" {
				sseWrite(w, fl, map[string]any{"type": "plan_end", "text": s})
			}
			// v2.7：给轨迹一个真实结局。
			//
			// 此前 handleAIChat 的 traceOutcome 声明后从未被赋值，
			// 导致 305 条轨迹 outcome 100% 是 aborted，**任何依赖结局的统计恒等于同一个值**。
			// 判据（按可靠性排序）：
			//   · 有工具失败但仍答完 → partial（结论有，但过程不干净）
			//   · 有工具失败且答不出内容 → failed
			//   · 正常答完 → success
			// **不能只看"模型有没有输出文字"** —— 那等于把「说了话」当「做成了」，
			// 与本项目反复反对的「执行即成功」是同一个错误。
			outcome := aiTurnOutcome(hasToolFailure, contentB.Len(), holdMenu)
			// 整轮一句话都没说出来、也没有任何工具步骤 —— 界面上不会出现任何新内容。
			// 此时若不补一句原因，用户看到的与"断流"一模一样："它自己停了"。
			// 有条件这么判：内容长度与步骤数都是本地事实，不是对模型意图的猜测。
			if contentB.Len() == 0 && len(plan.Steps) == 0 && !holdMenu {
				if outcome == outSuccess {
					outcome = outFailed // 一句话都没有，不能算成功
				}
				traceSetOutcome(outcome)
				sseDoneWith(w, fl, &usage, doneEmpty,
					"这一轮模型没有返回内容（可能被上游限流、截断，或请求参数不被接受）。可以重发一次，或换个说法描述你的问题。")
				return
			}
			traceSetOutcome(outcome)
			sseDoneUsageCtx(w, fl, &usage, msgs)
			return
		}

		// 有工具调用：逐个处理
		msgs = append(msgs, aiMsg{Role: "assistant", Content: contentB.String(), ReasoningContent: reasonB.String()})
		assistantIdx := len(msgs) - 1
		toolMsgs := []aiMsg{}

		for i := 0; i < len(acc); i++ {
			a, ok := acc[i]
			if !ok {
				continue
			}
			var args map[string]any
			argsStr := strings.TrimSpace(a.ArgsB.String())
			if argsStr == "" {
				argsStr = "{}"
			}
			if json.Unmarshal([]byte(argsStr), &args) != nil {
				args = map[string]any{}
			}
			def, known := aiToolRegistry[a.Name]
			toolMsg := aiMsg{Role: "tool", ToolCallID: a.ID}
			// v2.2 PolicyGate：先问策略再动手。forbidden 让模型当场放弃，
			// 而不是发出去被执行层拒绝——那样它会以为"再换个参数试试"，
			// 白花 token 且可能反复试探。
			verdict := PolicyGate(a.Name, policyTargetOf(a.Name, args), actAI)
			// v2.3 N1：裁决与选型进轨迹。plan 记"为什么选这个动作"，
			// policy 记"被判成什么档位、依据哪条规则"——归因到 rule 才谈得上改。
			tracePlanFromTool(a.Name, args)
			// v3.2 批量授权：用户在本任务里已经批准过"同类操作不再问"。
			// 这里把**生效档位**降为 auto —— 不是绕过 PolicyGate：授权本身就是用户给的，
			// 且范围被钉死在「本请求 / 同一工具族 / 剩余次数」三件事上，请求结束即失效。
			// 降档之后，下面的写工具分支不再命中（它要求 NeedsConfirm），直接落到执行。
			if verdict.Level == PolicyConfirm && !verdict.OptIn && aiGrantAllows(a.Name) {
				left := aiGrantTake(a.Name)
				auditNow(actAI, actAuthorize, a.Name, policyTargetOf(a.Name, args), resOK,
					"batch_grant left="+itoa(left))
				sseWrite(w, fl, map[string]any{"type": "grant_used", "tool": a.Name, "left": left,
					"label": aiGrantLabel(a.Name), "text": aiToolCnName(a.Name, args)})
				verdict.Level = PolicyAuto
				verdict.Reason = verdict.Reason + "（本任务内已批量授权）"
			}
			// 参数校验提前到这里，只为两个顺序上的理由（安全语义不变）：
			// ① forbid 必须先生效——否则模型会把「禁止」读成「参数写错了」反复重试；
			// ② 不能先弹确认卡——用户不该为一个注定失败的调用点头。
			// 真正的兜底仍在 aiExecTool（所有执行的唯一入口），这里只是提前拦。
			argErr := aiValidateToolArgs(a.Name, args)
			switch {
			case !known:
				toolMsg.Content = "错误：该工具不在白名单内"
				sseToolResult(w, fl, a.Name, toolMsg.Content, false)
			case def.Write && aiReadOnlyCur():
				// 手机端只读：写工具在这里就被挡住，**不进确认流程**。
				//
				// 为什么必须放在这个位置（而不是只靠 aiExecTool）：
				// 下面那个 `case def.Write && verdict.NeedsConfirm()` 会先把写工具
				// 转成确认卡，然后**就地等用户点按**（最长 10 分钟）。
				// 手机页面上没有确认按钮 —— 于是这一轮会一直挂着，
				// 用户看到的是"手机端对话转了十分钟不出结果"。
				// 执行层的闸在这种情况下根本轮不到执行（等不到确认就返回了）。
				//
				// 所以这里要在**进确认流程之前**就明确拒绝，
				// 并给模型一句能转述给用户的话。
				msg := "（系统）手机端是只读的，不支持执行「" + aiToolCnName(a.Name, args) +
					"」。请直接回答用户的问题；需要改动环境时请让用户在电脑上操作。"
				auditNow(actAI, "lan_write_blocked", a.Name, policyTargetOf(a.Name, args), resDenied,
					"手机端只读上下文里拒绝了写工具："+a.Name)
				warn(scSys, "AI", "手机端只读上下文拒绝了写工具「%s」", a.Name)
				toolMsg.Content = msg
				sseToolResult(w, fl, a.Name, msg, false)
				msgs = append(msgs, aiMsg{Role: "user", Content: msg})
				continue
			case verdict.Level == PolicyForbidden:
				policyRecord(verdict, "denied")
				tracePolicyDenied(verdict)
				msg := policyAIView(verdict)
				warn(scSys, "AI", "策略拒绝 %s：%s", a.Name, verdict.Reason)
				sseToolResult(w, fl, a.Name, msg, false)
				msgs = append(msgs, aiMsg{Role: "user", Content: "（系统）" + msg})
				continue
			case verdict.OptIn && !aiUserAskedFor(a.Name, msgs):
				// "需用户明确要求"的工具（如加白名单）：模型不能自作主张发起，丢弃并要求直接回答。
				// 同一轮拦截 ≥3 次说明模型在死循环重试，直接终止并给用户可见提示，避免日志刷屏。
				optInBlocked++
				warn(scSys, "AI", "已拦截模型未经要求发起的 %s 调用（第 %d 次）", a.Name, optInBlocked)
				if optInBlocked >= 3 {
					hint := "这个操作需要你明确说一句（例如「备份数据库」「加白名单」）我才会发起；也可以直接用界面上对应的按钮。"
					if lang == "en" {
						hint = "This action needs your explicit request (e.g. \"back up the database\", \"add to Defender whitelist\"); or use the matching button in the UI."
					}
					sseWrite(w, fl, map[string]any{"type": "delta", "text": "\n" + hint + "\n"})
					sseDoneUsageCtx(w, fl, &usage, msgs)
					return
				}
				msgs = append(msgs, aiMsg{Role: "user", Content: "（系统）不要发起用户没有要求的操作。请直接回答用户刚才的问题。"})
				continue
			case argErr != nil:
				// 参数不合规：不弹卡、不执行，把「哪个字段该是什么」交回模型。
				//
				// 以前这类调用会一路走到工具里，然后被类型断言静默吞掉
				// （`args["lines"].(float64)` 取不到就回默认值）——
				// 用户看到的是“跑了但结果不对”，模型也不知道自己传错了。
				// 现在退出码是明确的：模型拿到的就是一手错误信息，改一版就能继续。
				warn(scSys, "AI", "工具 %s 参数校验未通过：%v", a.Name, argErr)
				toolMsg.Content = argErr.Error()
				hasToolFailure = true
				sseToolResult(w, fl, a.Name, firstLines(toolMsg.Content, 300), false)
				aiMissionStep(a.Name, policyTargetOf(a.Name, args),
					planLine(a.Name, policyTargetOf(a.Name, args)), false, toolMsg.Content, causeDecision)
				continue
			case def.Write && verdict.NeedsConfirm():
				// 写工具：转确认流程。v3.2 起**不再结束回合**——就地等用户点按，
				// 等到就接着执行、继续同一个循环；等不到（超时/断开/旧前端）才退回
				// 「发 done(awaiting_confirm) 结束、客户端带 confirm 重新提交」的老路。
				//
				// 为什么值得改：老路每一次确认都要重发 system + 26 个工具定义 + 全部历史，
				// 一次三步任务要重建三次上下文——**丢缓存、丢预算、还把一次任务切成三段**。
				// v2.3 N1：confirm 档也进轨迹。与 forbidden 不同，它不是"拒绝"，
				// 而是"用户有机会点头"——两者的区别在归因时很关键：
				// forbidden 说明规则太严，confirm 说明档位合适但用户没批。
				tracePolicy(verdict, "pending")
				// ---- v2.9：先把话说完，再弹卡 ----
				//
				// **用户是"基于结论"决定要不要点头的**，而模型的话在这里会被掐断。
				// 实测（hang_service 三次里两次）：诊断完全正确，
				// 却停在「我先发起重启」——**用户在界面上看到的也是半句话**。
				//
				// 顺序不能反：先看到结论 → 再决定要不要授权。
				// 而确认后的那一段已经执行完了再说就晚了。
				//
				// 补答失败也不影响主流程（宁可半句，不要卡住整个回合）。
				if !preflight {
					aiPreconfirmExplain(ctx, w, fl, msgs, aiToolCnName(a.Name, args), lang, &usage)
				}
				// T1.1：发卡即登记原始参数——确认回来时服务端按登记的副本执行，
				// 客户端回传的 args 只用于哈希比对（不一致即拒绝，见 aiConfirmGate）。
				aiRememberPending(a.ID, a.Name, args)
				aiMissionAwaitConfirm(a.Name, aiToolCnName(a.Name, args)) // 断点登记（T3）
				// 影响面预演随确认卡一起出现：这是写操作的必经关口，
				// 比“让模型记得先 preview_action”可靠。
				sseWrite(w, fl, map[string]any{"type": "confirm_request", "tool_call_id": a.ID, "tool": a.Name, "args": args,
					"text": aiImpactCardText(a.Name, args)})
				// 把带 tool_calls 的 assistant 消息留在 msgs 里：协议要求工具结果跟随它；
				// 若最终退回旧路径，下次请求开头会被 aiTrimDanglingToolCalls 剥掉。
				// **注意：这里只登记"要等的是一个工具"，真正的 append 交给循环末尾的
				// 公共尾巴**——两边各 append 一次会让同一条 assistant 消息里出现两个
				// 相同 tool_call_id，上游直接 400（实测：Duplicate value for
				// 'tool_call_id' of call_xxx in message[5]）。append 只能有一个地方。
				d, ok := aiAwaitConfirm(ctx, w, fl, a.ID)
				if !ok {
					sseDoneConfirm(w, fl, &usage)
					return
				}
				// 执行/拒绝都发生在**这一侧**（w/fl 是本次请求的）：审计、SSE 与旧路径一致
				confirmRes := aiConfirmApply(w, fl, a.Name, d)
				// 用户勾了"后续同类不再问"：开一条本请求内的授权（仅服务启停族，2 次）
				if d.Batch {
					if left, opened := aiGrantOpen(a.Name); opened {
						auditNow(actAI, "ai_grant_open", a.Name, policyTargetOf(a.Name, args), resOK, "left="+itoa(left))
						sseWrite(w, fl, map[string]any{"type": "grant_open", "tool": a.Name, "left": left,
							"label": aiGrantLabel(a.Name)})
					}
				}
				if d.Proceed {
					sseWrite(w, fl, map[string]any{"type": "delta",
						"text": "✓ 已执行：" + aiToolCnName(a.Name, args) + " —— " + firstLines(strings.TrimSpace(confirmRes), 160) + "\n\n"})
				} else {
					sseWrite(w, fl, map[string]any{"type": "delta",
						"text": "✗ 已取消：" + aiToolCnName(a.Name, args) + "\n\n"})
				}
				// 结果交给公共尾巴统一 append（role=tool + tool_call_id 成对出现）
				toolMsg.Content = aiClampToolResult(a.Name, confirmRes)
				// 行动落盘（T2）：写工具经确认执行的这一步同样记账
				confirmCause := ""
				if !d.Proceed {
					confirmCause = causeDecision
				} else if !aiToolOKFromText(confirmRes) {
					confirmCause = classifyFailureText(a.Name, confirmRes)
				}
				aiMissionStep(a.Name, policyTargetOf(a.Name, args),
					planLine(a.Name, policyTargetOf(a.Name, args)),
					d.Proceed && aiToolOKFromText(confirmRes), confirmRes, confirmCause)
				if !d.Proceed {
					hasToolFailure = true
				}
				// 确认卡是中途暂停，不是回合结束：批准/拒绝之后模型都必须收尾。
				// 放行时它还要读复验结论；拒绝时它要给出替代步骤——两种都以
				// 结构块收口，否则用户看到的是"✓ 已执行"这半句话。
				confirmDone = true
				// 卡在这一轮上时（最常见：诊断占满预算，恢复只能放在最后），
				// 光有提示没有轮次也没用——补一轮，让"执行→复验→结论"真正跑完。
				if before := gov.max; gov.extendForVerdict(turn) {
					info(scSys, "AI", "确认卡执行后补一轮收尾（%d → %d）", before, gov.max)
					sseWrite(w, fl, map[string]any{"type": "plan_extend",
						"max_turns": gov.max, "reason": "确认卡执行完，留一轮给结论"})
				}
			default:
				// v2.3 N5：执行前先把"正在做什么"告诉用户。
				// 以前用户只能在全部跑完后才知道它做了什么，
				// 中间十几秒完全不知道是在工作还是在卡住。
				tgt := policyTargetOf(a.Name, args)
				// v2.3 N8：同一工具+同一参数已失败 ≥2 次时，在执行前就拦住，
				// 并给出**具体的替代动作**。放到执行后判是晚了——
				// 第三次调用已经烧掉了，模型也已经被自己的失败结果带偏了。
				if rp.shouldIntervene(a.Name, tgt) {
					key := replanKey(a.Name, tgt)
					rp.stuckTools[key] = true
					hint := replanHint(a.Name, tgt)
					warn(scSys, "AI", "%s 用相同参数已失败 %d 次，插入换思路引导",
						a.Name, rp.fails[key])
					auditNow(actAI, "ai_stuck", a.Name, tgt, resFail,
						"同一动作连续失败 "+itoa(rp.fails[key])+" 次，插入换思路引导")
					// 用 user 消息承载：合成 assistant+tool 会触发 thinking 模型 400
					toolMsg.Content = hint
					// ok=false：这是"同一动作连续失败"后插入的换思路引导，不是成功结果
					sseToolResult(w, fl, a.Name, firstLines(hint, 300), false)
					sseWrite(w, fl, map[string]any{"type": "delta",
						"text": "\n" + replanUserNotice(a.Name, tgt, rp.fails[key]) + "\n"})
					toolMsgs = append(toolMsgs, toolMsg)
					continue
				}
				plan.add(a.Name, tgt, planLine(a.Name, tgt))
				sseWrite(w, fl, map[string]any{"type": "plan_step",
					"seq": len(plan.Steps), "tool": a.Name,
					"target": tgt, "text": planLine(a.Name, tgt)})
				res, exErr := aiExecTool(a.Name, args)
				// 只截"可重查"的工具（日志/SQL/搜索/审计/诊断），且截断时把"怎么继续查"
				// 一起写给模型；read_file 与判据类工具不截——砍它们等于砍能力。
				// 工具结果会永久留在历史里，每轮前缀都要重算它，这是命中率之外的第二笔账。
				toolMsg.Content = aiClampToolResult(a.Name, res)
				// 轨迹记步已挪进 aiExecTool（执行层）：写工具走"确认续跑"那条路
				// 不经过这里，记录留在调用点会漏掉它。
				if exErr != nil {
					rp.markFail(a.Name, tgt)
					hasToolFailure = true
					toolMsg.Content = "执行出错：" + exErr.Error()
				}
				sseToolResult(w, fl, a.Name, firstLines(toolMsg.Content, 300), exErr == nil)
				// 行动落盘（Phase 1 T2）：每个步骤完成即写 PlanStepRecord，
				// 断流时已发生的步骤不丢——续作靠它回放。
				aiMissionStep(a.Name, tgt, planLine(a.Name, tgt), exErr == nil, toolMsg.Content,
					classifyFailureCause(a.Name, exErr, toolMsg.Content))
				// ---- v2.9：复验结果上界面 ----
				//
				// 以前用户看到的是**模型对复验结果的转述** ——
				// 那正是「执行即成功」在展示层的重演：
				// AI 说「已恢复正常」，而复验其实失败了。
				//
				// 现在把结构化结论自己发出去（ok/verified/msg/evidence），
				// 由前端渲染成状态徽章。**徽章不依赖模型怎么描述。**
				//
				// v3.0 T1.7：条件从「工具是 verify_environment」放宽为
				// 「这次执行产生了复验结论」。原因只有一个：
				// **判据要读系统记录，那系统就得把结论记全**。
				// 启动即复验（start_service / restart_service）也是复验，
				// 不记录它，判据就只能靠工具名猜——那是把动作当结果。
				// 多发的 `tool` 字段让下游能分辨结论是哪次动作产生的。
				if vr, ok := aiTakeVerify(); ok {
					aiMissionVerify(vr) // 行动收口判据（红线 1）：结论先记账再发事件
					// **类名由 Go 侧算**：三态判定只有一份实现。
					// 让 JS 自己判的话，两处会独立演化 ——
					// 一处改了另一处没改，徽章就会显示错误状态，
					// 而徽章的全部价值就是「它说验了就是真验了」。
					sseWrite(w, fl, aiVerifyEvent(a.Name, vr))
				}
				// 提额判定放在**工具执行之后**：调用前不知道结果，
				// 而"这一轮有没有换来新信息"正是要看结果才知道。
				// 失败不计入 productive——失败那一轮没有推进认知。
				if exErr == nil {
					if raised, newMax := gov.observe(a.Name); raised {
						info(scSys, "AI", "每一轮都有新信息，工具调用预算从 %d 提到 %d 轮",
							newMax-budgetEscalateStep, newMax)
						auditNow(actAI, "ai_budget_raised", a.Name, gov.base.Reason, resOK,
							fmt.Sprintf("%d->%d", newMax-budgetEscalateStep, newMax))
						sseWrite(w, fl, map[string]any{"type": "plan_extend",
							"max_turns": newMax, "reason": "每一轮都有新信息，自动放宽上限"})
					}
				}
			}
			msgs[assistantIdx].ToolCalls = append(msgs[assistantIdx].ToolCalls, func() aiToolCall {
				var t aiToolCall
				t.ID = a.ID
				t.Type = "function"
				t.Function.Name = a.Name
				t.Function.Arguments = argsStr
				return t
			}())
			toolMsgs = append(toolMsgs, toolMsg)
		}
		msgs = append(msgs, toolMsgs...)
		// 确认卡走完（批准或拒绝）后，尾部补一次收尾要求。
		// 只加一次：模型若还想查一步，它仍可调工具；结构块的要求不会因此消失，
		// 也不会每轮重复堆同一段提示把尾部撑大。
		if confirmDone && !confirmAsked {
			msgs = append(msgs, aiMsg{Role: "user", Content: aiVerdictAskAfterConfirm})
			confirmAsked = true
		}
		// 继续下一轮（模型消化工具结果）
	}
	// 预算用尽：**必须说清楚**。
	// 这与 v2.0 修掉的"谎报成功"同源——没把"到此为止"说出口，
	// 用户看到的是一段没答完的话，既不知道停在哪也不知道为什么。
	budget.Max = gov.max // 用提额后的真实上限，不让用户看到已经作废的初值
	notice := budgetNotice(budget, gov.max)
	warn(scSys, "AI", "工具调用预算用尽（%d 轮，%s），已 %d 步",
		gov.max, budget.Reason, len(plan.Steps))
	auditNow(actAI, "ai_budget_exhausted", "", budget.Reason, resFail,
		fmt.Sprintf("max=%d steps=%d raised=%d", gov.max, len(plan.Steps), gov.escalated))
	if s := planSummary(plan, notice); s != "" {
		sseWrite(w, fl, map[string]any{"type": "plan_end", "text": s})
	}
	sseWrite(w, fl, map[string]any{"type": "delta", "text": "\n" + notice + "\n"})
	// v2.7：预算耗尽是**没有达成**，不是成功。
	// 内容可能已经给了一部分，但那属于 partial —— 有产出、没做完。
	traceSetOutcome(outPartial)
	sseDoneUsageCtx(w, fl, &usage, msgs)
}
