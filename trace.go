package main

// trace.go —— v2.2 M9：任务轨迹（Trace）
//
// ## 为什么 Audit 不够
//
// 现在的 audit 是**流水**：一行一条操作。它能回答"谁在什么时候做了什么"，
// 但回答不了"AI 到底有没有在瞎试"——因为流水里没有"这是一次尝试"的概念，
// 同一个任务里 AI 连试五次-start_service 和一次成功的-start_service，
// 在 audit 里长得一模一样，只是多了四行。
//
// 而"无效操作次数"与"验证准确性"这两个指标都依赖这个区分：
// 前者要数"任务内与目标无关的调用"，后者要把助手的最终声明与复验结论比对。
// 缺了 trace_id，这两项指标在基线报告里只能写"不可测"。
//
// ## 最小版范围（v2.2）
//
// 1. `trace_id` 贯通审计——**现有几十个 audit 调用点零改动**（靠原子变量自动填充）
// 2. Trace 结构与落盘，与 Audit **分文件存**
// 3. AI 工具调用记 step
//
// Plan / Policy / Human Intervention / Recovery 四个环节留到 v2.3：
// 它们依赖 Plan 层与 Human Trace，现在记了也只能是空壳。
//
// ## 为什么分文件而不是塞进 audit
//
// |         | Audit                    | Trace              |
// |---------|--------------------------|--------------------|
// | 目的    | 合规留痕、防抵赖          | 优化与学习          |
// | 粒度    | 一条操作一行              | 一次任务一条        |
// | 保留期  | 30 天                    | 短（轨迹数据量大）  |
// | 可变性  | 不可变、只追加            | 可裁剪              |
//
// 把 Trace 塞进 audit 会让审计文件体积翻十倍，而合规留痕并不需要轨迹信息。
//
// ## 并发说明（必须知道的一点）
//
// EnvKit 是单用户本地工具，但守护 goroutine（链端守护）与用户操作可能并发。
// traceID 用 atomic.Value 存全局：**并发时可能把两个任务的操作记到同一条轨迹上**。
// 这是刻意的取舍——为它做 per-goroutine 上下文传递要改所有任务函数签名，
// 收益（轨迹归属精确）远小于代价（几十个调用点与测试的改动面）。
// 真正需要精确归属时（v2.3 的 Human Trace），会改成显式传入。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// traceIDHolder 用 atomic 存当前 traceID，避免每次审计都加锁。
var traceIDHolder atomic.Value // string

// currentTraceID 返回当前任务轨迹 ID；无任务时返回空串。
func currentTraceID() string {
	v, _ := traceIDHolder.Load().(string)
	return v
}

// ===== Trace 环节 =====

// Trace 环节常量。完整十二环节在规划里，这里只落地当前能真实填上的。
const (
	phAction   = "action"   // 执行了一个动作
	phEvidence = "evidence" // 拿到客观证据
	phVerify   = "verify"   // 复验结论
	phFailure  = "failure"  // 失败及归类
	phSuccess  = "success"  // 达成目标
)

// TraceStep 轨迹里的一步。
type TraceStep struct {
	Seq        int    `json:"seq"`
	Phase      string `json:"phase"`  // 见上方环节常量
	Actor      string `json:"actor"`  // user | ai | guard | system
	Action     string `json:"action"` // 工具名或动作名
	Target     string `json:"target,omitempty"`
	Result     string `json:"result,omitempty"`
	DurMs      int64  `json:"dur_ms,omitempty"`
	ErrKind    string `json:"err_kind,omitempty"`
	CauseLayer string `json:"cause_layer,omitempty"` // observation/fact/inference/decision/execution/verify
	Evidence   string `json:"evidence,omitempty"`    // **摘要**，不是全文——Trace 要能裁剪
}

// Trace 一次任务的完整轨迹。
type Trace struct {
	TraceID  string      `json:"trace_id"`
	Goal     string      `json:"goal,omitempty"` // 用户诉求（截断）
	Actor    string      `json:"actor"`          // 发起主体
	Started  string      `json:"started"`
	Ended    string      `json:"ended,omitempty"`
	Outcome  string      `json:"outcome,omitempty"` // success | failed | aborted | partial
	Verified bool        `json:"verified"`          // 是否有复验结论
	Steps    []TraceStep `json:"steps"`

	// Token 用量（v2.7 新增）。**此前磁盘上完全没有 token 数据** ——
	// aiUsage 统计好后只走 SSE 发给前端就丢弃，导致「过去 30 天 token 消耗」
	// 这类看板指标无源可算。这里落盘后才可统计。
	//
	// 用指针而非零值：没跑过的回合与跑了但上游没报 usage 要能区分开，
	// 前者是「无数据」，后者是「上游不支持 usage 字段」。
	Usage *TraceUsage `json:"usage,omitempty"`
}

// TraceUsage 一次 AI 回合的 token 用量。跨多轮工具调用累加。
type TraceUsage struct {
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	// Hit/Miss 是缓存细分，DeepSeek 专有；自定义服务商通常只有总量。
	// HasCache=false 时这两个数无意义，看板必须分开显示而不是当 0。
	Hit      int64 `json:"cache_hit,omitempty"`
	Miss     int64 `json:"cache_miss,omitempty"`
	HasCache bool  `json:"has_cache"`
	// Turns 是**收尾时写用量的次数**，不是上游往返次数。
	//
	// 口径必须说清：recordTurnUsage 只在 sseDoneUsage / sseDoneConfirm 里被调用，
	// 传进来的是整个回合的累计值。所以"两次上游往返 + 一次收尾"这里记 1，
	// 而"等确认后收尾"会记 2。原先注释写成"上游往返次数"是错的，
	// 谁按那个口径去算平均往返都会得到偏小的数。
	Turns int `json:"turns,omitempty"`
}

// ===== outcome 判定 =====

// 轨迹结局取值。
const (
	outSuccess = "success"
	outFailed  = "failed"
	outAborted = "aborted"
	outPartial = "partial"
)

// traceOutcomeBox 让 AI 回合能把结局写回给 handleAIChat 的 defer。
//
// ## 为什么需要它
//
// `handleAIChat` 用 `defer endTrace(traceOutcome)` 收尾，而 `traceOutcome`
// 在那里声明后**从未被赋值**——实测 305 条 trace 的 outcome 100% 是 `aborted`，
// success / failed 只在测试代码里出现过。
// 后果不是「字段不好看」，而是**任何依赖 outcome 的统计都恒等于同一个值**：
// 恢复数字、成功��、失败率全部算不出来。
//
// 之所以一直没被发现：所有结局常量在测试里都被正确传入了，
// **单测全绿，但生产路径一个都没走到**。
type traceOutcomeBox struct {
	mu      sync.Mutex
	outcome string
	tokens  int // 记了几次 usage 事件，用于统计上游往返
	used    aiUsage
	hasUse  bool
}

func (b *traceOutcomeBox) set(o string) {
	b.mu.Lock()
	if b.outcome == outAborted || b.outcome == "" {
		// aborted 是默认值，只有「还没被明确判过」时才允许被覆盖。
		// 不这样做的话：先判 failed 又判 success 的路径会被最后一个静默改写。
		b.outcome = o
	}
	b.mu.Unlock()
}

func (b *traceOutcomeBox) get() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outcome == "" {
		return outAborted
	}
	return b.outcome
}

func (b *traceOutcomeBox) addUsage(u *aiUsage) {
	if u == nil || (u.Prompt == 0 && u.Completion == 0) {
		return
	}
	b.mu.Lock()
	b.used.Prompt += u.Prompt
	b.used.Completion += u.Completion
	b.used.Hit += u.Hit
	b.used.Miss += u.Miss
	if u.HasCache {
		b.used.HasCache = true
	}
	b.tokens++
	b.hasUse = true
	b.mu.Unlock()
}

func (b *traceOutcomeBox) usage() *TraceUsage {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.hasUse {
		return nil
	}
	return &TraceUsage{
		Prompt: b.used.Prompt, Completion: b.used.Completion,
		Hit: b.used.Hit, Miss: b.used.Miss,
		HasCache: b.used.HasCache, Turns: b.tokens,
	}
}

// currentOutcomeBox 返回本回合的结局记录器；无任务时 nil。
func currentOutcomeBox() *traceOutcomeBox {
	traceMu.Lock()
	defer traceMu.Unlock()
	return traceOutcomeCur
}

// traceMaxSteps 单条轨迹的步数上限。超过后只记数不记内容——
// 死循环的 AI 能把轨迹写到几十 MB，那本身就说明出问题了。
const traceMaxSteps = 120

// traceTruncatedCount 记录被丢弃的步数。
const traceTruncatedCount = 9999

// ===== 生命周期 =====

var (
	traceMu   sync.Mutex
	traceCur  *Trace
	traceFile *os.File
	// traceOutcomeCur 本回合的结局记录器。v2.7 新增 ——
	// 此前 handleAIChat 里的 traceOutcome 是死变量，结局恒为 aborted。
	traceOutcomeCur *traceOutcomeBox
)

// beginTrace 开启一条任务轨迹，并把它设为当前任务。
// 返回 traceID；后续 audit 调用会自动带上它。
func beginTrace(goal, actor string) string {
	id := "t-" + time.Now().Format("20060102-150405") + "-" + traceRand()
	tr := &Trace{
		TraceID: id,
		Goal:    firstLines(strings.TrimSpace(goal), 120),
		Actor:   actor,
		Started: time.Now().Format("2006-01-02 15:04:05.000"),
		Steps:   []TraceStep{},
	}
	traceMu.Lock()
	traceCur = tr
	traceOutcomeCur = &traceOutcomeBox{}
	traceMu.Unlock()
	traceIDHolder.Store(id)
	return id
}

// endTrace 收尾并落盘。outcome 取值见 Trace.Outcome。
//
// v2.7：outcome 会被**本回合实际发生的结局**覆盖（见 traceOutcomeBox.set），
// 兜底仍是 aborted —— 「没结论」与「判定为中断」是两件事，不能混。
// 同时把 token 用量挂到轨迹上。
func endTrace(outcome string) {
	traceMu.Lock()
	tr := traceCur
	traceCur = nil
	box := traceOutcomeCur
	traceOutcomeCur = nil
	traceMu.Unlock()
	if tr == nil {
		return
	}
	traceIDHolder.Store("")
	tr.Ended = time.Now().Format("2006-01-02 15:04:05.000")
	// 本回合有明确判定就用它，否则用调用方给的（兜底 aborted）
	if box != nil {
		if got := box.get(); got != outAborted {
			outcome = got
		}
		tr.Usage = box.usage()
	}
	tr.Outcome = outcome
	for _, s := range tr.Steps {
		if s.Phase == phVerify {
			tr.Verified = true
			break
		}
	}
	traceWrite(tr)
}

// traceStep 记一步。**必须在没有任务时静默丢弃**——
// 守护 goroutine 与用户操作并行，不是每条操作都属于某个 AI 任务。
func traceStep(phase, actor, action, target, result string, durMs int64, errKind, evidence string, cause ...string) {
	traceMu.Lock()
	defer traceMu.Unlock()
	if traceCur == nil {
		return
	}
	tr := traceCur
	if len(tr.Steps) >= traceMaxSteps {
		// 保留一个"被截断"的占位步，让看轨迹的人知道后面还有但没记
		if len(tr.Steps) == traceMaxSteps {
			tr.Steps = append(tr.Steps, TraceStep{
				Seq: tr.Seq(), Phase: "truncated", Action: "steps_exceeded",
			})
		}
		return
	}
	causeLayer := ""
	if len(cause) > 0 {
		causeLayer = cause[0]
	}
	tr.Steps = append(tr.Steps, TraceStep{
		Seq:        len(tr.Steps) + 1,
		Phase:      phase,
		Actor:      actor,
		Action:     action,
		Target:     target,
		Result:     result,
		DurMs:      durMs,
		ErrKind:    errKind,
		CauseLayer: causeLayer,
		Evidence:   firstLines(evidence, 300),
	})
}

// Seq 当前步数（线程安全）。
func (t *Trace) Seq() int { return len(t.Steps) }

// currentTraceSnapshot 取当前轨迹的浅拷贝，供 UI / API 展示。
func currentTraceSnapshot() *Trace {
	traceMu.Lock()
	defer traceMu.Unlock()
	if traceCur == nil {
		return nil
	}
	cp := *traceCur
	cp.Steps = append([]TraceStep(nil), traceCur.Steps...)
	return &cp
}

// ===== 落盘 =====

// traceToolStep 把一次 AI 工具执行记成轨迹的一步，并据结果追加 verify/failure 步。
//
// 调用点只有 aiExecTool 一个（执行层），四个执行入口——预检命中、意图兜底、
// 模型 tool_call、确认续跑——全都经过它。
// "无效操作次数"这个指标就是从这些步算的：同一 action 连续失败 ≥2 次、
// denied 后仍重试、只读工具读了个与任务无关的东西，都能在轨迹里看出来。
// **记录留在某个调用点上是不行的**：写工具全部走"确认续跑"，那个调用点
// 永远看不到它们（实测 steps 为空，详见 aiExecTool 里的注释）。
//
// 为什么要拆成两步而不是一步：指标口径里"无效操作"看的是 action 序列，
// 而"验证准确性"要看的是有没有复验结论——混在一条里就都算不清了。
func traceToolStep(tool string, args map[string]any, res string, err error, durMs int64) {
	res2 := "ok"
	if err != nil {
		res2 = "fail"
	}
	cause := classifyFailureCause(tool, err, res)
	traceStep(phAction, actAI, tool, policyTargetOf(tool, args), res2, durMs, "", "", cause)
	if err != nil {
		traceStep(phFailure, actAI, tool, policyTargetOf(tool, args), "fail", 0, "tool_error", firstLines(err.Error(), 200), cause)
		return
	}
	// 复验类工具的结果本身就是证据。result 不能用固定 "ok"：
	// verify_goal 未通过时返回 error，若这里硬写 ok，轨迹会把失败验成成功。
	if strings.HasPrefix(tool, "verify_") {
		traceStep(phVerify, actAI, tool, policyTargetOf(tool, args), res2, 0, "", firstLines(res, 300))
		return
	}
	// 启停类工具返回里有复验结论（aiStartVerify 会走 verify_environment）
	if s := traceExtractVerify(res); s != "" {
		traceStep(phVerify, actAI, tool, policyTargetOf(tool, args), "ok", 0, "", s)
	}
}

// traceExtractVerify 从工具返回文本里抽出复验结论。
// 判据是「已复验通过 / 未复验 / 复验未通过」这几个固定说法——它们由
// aiVerifyText 统一产出，不要在这里重新定义语义。
func traceExtractVerify(res string) string {
	for _, k := range []string{"已复验通过", "复验未通过", "未复验"} {
		if i := strings.Index(res, k); i >= 0 {
			return firstLines(res[i:], 200)
		}
	}
	return ""
}

// traceDir 轨迹所在目录。抽成变量供单测替换。
// 注意：查询与清理都从这里解析目录，而不是各写一遍 exeDir()——
// 之前 tracePath 可替换但 traceQuery 仍写死 exeDir()，导致单测读不到临时文件。
var traceDir = func() string { return exeDir() }

// tracePath 当前轨迹文件（按天）。
var tracePath = func() string {
	return filepath.Join(traceDir(), "trace-"+time.Now().Format("20060102")+".jsonl")
}

func traceWrite(tr *Trace) {
	if tr == nil {
		return
	}
	b, err := json.Marshal(tr)
	if err != nil {
		return
	}
	f, err := os.OpenFile(tracePath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		// 轨迹写不了不该影响业务——它是优化手段，不是控制手段
		warn(scSys, "审计", "轨迹文件无法写入（%v），本次任务轨迹未留痕", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// traceFilter 轨迹查询的过滤条件。全零值 = 全部。
//
// Q 的大小写归一放在调用处（traceMatches 只接受已小写化的关键词）——
// 避免"每行都 ToLower 一遍"这种在热路径上重复做同一件事的写法。
type traceFilter struct {
	Outcome string    // 结局精确匹配
	Q       string    // 关键词（大小写不敏感，匹配 goal / trace_id / 每步 action 与 target）
	Since   time.Time // 起点（含）；零值 = 不限
	OnlyBad bool      // 只看有问题的（见 traceIsBad）
}

// traceQuery 读取最近 n 条轨迹（新在前），按结局过滤。
func traceQuery(n int, outcome string) []Trace {
	return traceQueryFiltered(n, traceFilter{Outcome: outcome})
}

// traceQueryFiltered 读取最近 n 条**满足过滤条件**的轨迹（新在前）。
//
// 关键点：过滤发生在**截断之前**。老实现是先取满 n 条再过滤的话，
// "搜一个只在三天前出现过一次的动作"会因为最近 n 条里没有它而永远搜不到——
// 那是最容易被当成"这功能坏了"的形态。
func traceQueryFiltered(n int, f traceFilter) []Trace {
	if n <= 0 {
		n = 50
	}
	q := uq(f.Q)
	var out []Trace
	files, _ := filepath.Glob(filepath.Join(traceDir(), "trace-*.jsonl"))
	// 按天倒序：文件名里的日期是定长 8 位，字符串排序即时间排序
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	for _, p := range files {
		if !f.Since.IsZero() {
			d := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "trace-"), ".jsonl")
			if t, err := time.ParseInLocation("20060102", d, time.Local); err == nil && t.Before(f.Since) {
				continue // 整天的文件都早于起点，不必读
			}
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		for j := len(lines) - 1; j >= 0; j-- {
			ln := strings.TrimSpace(lines[j])
			if ln == "" {
				continue
			}
			var t Trace
			if json.Unmarshal([]byte(ln), &t) != nil {
				continue
			}
			if !traceMatches(&t, f, q) {
				continue
			}
			out = append(out, t)
			if len(out) >= n {
				return out
			}
		}
	}
	return out
}

// cleanupOldTraces 清理过期轨迹文件。保留期比审计短——
// 轨迹用于近期调优，长期没有价值，而它比审计大得多。
// 天数从 v3.4 起由 dev 段配置（trace_retention_days，默认 14）；
// main.go 启动清理链调用（此前该函数存在但从未被接线）。
func cleanupOldTraces() {
	cutoff := time.Now().AddDate(0, 0, -devSnap().traceRetentionDays())
	files, _ := filepath.Glob(filepath.Join(traceDir(), "trace-*.jsonl"))
	for _, p := range files {
		name := filepath.Base(p)
		d := strings.TrimSuffix(strings.TrimPrefix(name, "trace-"), ".jsonl")
		t, err := time.Parse("20060102", d)
		if err != nil || t.Before(cutoff) {
			_ = os.Remove(p)
		}
	}
}

// traceSeq 轨迹序号。Windows 上 time.Now() 精度约 0.5~15ms，
// 循环里连续开启轨迹时纳秒时间会重复——实测 200 次连开会撞号，
// 而 trace_id 撞号会让两条任务的审计与轨迹混在一起，指标就算不准了。
var traceSeq atomic.Uint32

// traceRand 生成 6 位后缀（时间 4 位 + 序号 2 位），保证同一时刻多次开启也不撞号。
func traceRand() string {
	const hexd = "0123456789ABCDEF"
	n := uint32(time.Now().UnixNano())
	s := traceSeq.Add(1)
	return string([]byte{
		hexd[(n>>12)&0xF], hexd[(n>>8)&0xF], hexd[(n>>4)&0xF], hexd[n&0xF],
		hexd[(s>>4)&0xF], hexd[s&0xF],
	})
}
