package main

// EnvKit AI 助手：配置与密钥管理（OpenAI 兼容协议，Key 走 DPAPI 加密存储）。
// 对话循环见 ai_loop.go，工具注册表见 ai_tools.go。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"envkit/internal/platform"
)

type AIConfig struct {
	Enabled     bool    `json:"enabled"`
	Provider    string  `json:"provider"`
	BaseURL     string  `json:"base_url"`
	APIKey      string  `json:"api_key"`
	Model       string  `json:"model"`
	Temperature float64 `json:"temperature"`
	MaxTokens   int     `json:"max_tokens"`
	// ReasoningEffort 思考强度。取 DeepSeek V4 官方语义的三档（顶层参数，非 OpenAI 标准）：
	//
	//	low  轻度推理：简单任务、快速响应
	//	high 标准推理：服务端默认值，日常与代码场景
	//	max  深度推理：复杂推理、长程 Agent 任务
	//
	// 空串 = 不发送该字段，完全交给模型自身默认——这是升级前的行为，
	// 新能力不该在升级后立刻改变既有请求形状（与 MemoryEnabled 同一原则）。
	// medium / xhigh 在服务端会被映射成 high；这里归一化时就折成 high，
	// 避免"配了却看不出区别"。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// UtilityModel 「杂活」用的模型（滚动摘要这类用户看不见的内部调用）。
	//
	// 摘要一次最长 60s、一个长对话要跑 3~4 次，用旗舰模型纯属浪费：
	// 它干的是"把前文压成要点"，不需要旗舰推理。留空 = 跟主模型一样
	// （**默认留空**，新能力不该在升级后立刻改变既有行为）。
	//
	// 只用于内部调用；用户能看见的回答（含断流补答、诊断解读）一律仍走主模型——
	// 那些是要交付给用户的结论，不该为了省钱降级。
	UtilityModel string `json:"utility_model"`
	// MemoryEnabled 记忆层总开关（v2.0）。默认关闭——新能力不该在升级后立刻改变
	// 既有 Agent 行为，须由使用者显式确认才介入提示词。
	MemoryEnabled bool `json:"memory_enabled"`
	// Quirks 按模型记录上游参数怪癖（自动学习，避免每次请求都踩同一个坑）
	Quirks map[string]AIQuirk `json:"quirks,omitempty"`
}

// aiMemoryOn 记忆层是否启用。未启用时：快照不注入、记忆类工具不注册、面板只读。
func aiMemoryOn() bool {
	return aiSnap().MemoryEnabled
}

// aiUtilityModel 「杂活」调用该用哪个模型：配了 utility_model 就用它，否则回落主模型。
//
// 只给**用户看不见的内部调用**用（目前只有滚动摘要）。判据很实在：
// 这类调用失败了用户不会知道，成功了也只是一段备忘 —— 用旗舰模型付全价没有收益。
// 凡是会出现在对话里的输出（结论、补答、诊断解读）都不许走这里。
func aiUtilityModel() string {
	if m := strings.TrimSpace(aiSnap().UtilityModel); m != "" {
		return m
	}
	return aiSnap().Model
}

// AIQuirk 某个模型的上游参数怪癖（全部可自动学习并持久化）
type AIQuirk struct {
	TempMode       string `json:"temp_mode,omitempty"`        // "" 用配置值 | "one" 固定 1 | "none" 不发送
	MaxTokensField string `json:"max_tokens_field,omitempty"` // "" 用 max_tokens | "max_completion_tokens"
	NoTools        bool   `json:"no_tools,omitempty"`         // 模型不支持 function calling
	// NoReasoningEffort 上游不认识思考强度参数（换字段也救不回来时）。
	// 学到后停止发送，避免每次都 400；配置值保留，换回支持的模型时自动恢复。
	NoReasoningEffort bool `json:"no_reasoning_effort,omitempty"`
	// EffortField 错误收敛学到的字段名（如 thinking_level）。
	// 非空时压过 aiEffortPlanFor 的家族映射表——上游亲口说的比文档可信。
	EffortField string `json:"effort_field,omitempty"`
	// EffortCap 该模型实际接受的最高档（如只到 high）。
	// 学到后低档照常发、超出的档自动封顶，而不是整个关掉思考强度。
	EffortCap string `json:"effort_cap,omitempty"`
}

// aiReasoningEffortLevels 思考强度的三档合法值（DeepSeek V4 官方语义）。
// 不采用 OpenAI 的 minimal/medium/xhigh 命名：本项目以 DeepSeek 适配为先，
// 多出来的档位在服务端也会被折成 high，留三种更不容易配出"看起来不同其实相同"的档。
var aiReasoningEffortLevels = []string{"low", "high", "max"}

// normalizeReasoningEffort 归一化思考强度：
//   - 空 / default / auto → 空（不发送，服务端默认）
//   - minimal → low，medium / xhigh → high（同义折叠，服务端本来就如此映射）
//   - 其余非法值 → 空，不让一个手滑的字符串把每个请求都变成 400
func normalizeReasoningEffort(v string) string {
	switch s := strings.ToLower(strings.TrimSpace(v)); s {
	case "", "default", "auto":
		return ""
	case "minimal":
		return "low"
	case "medium", "xhigh", "extra_high", "extrahigh":
		return "high"
	case "low", "high", "max":
		return s
	}
	return ""
}

// aiReasoningEffortSent 本次请求实际发出的思考强度（"off" = 未发送）。
// 日志专用：配置里有档位、但被适配层封顶/换字段/停发时，两者必须能区分——
// 否则用户看到"设了 max 没效果"无法判断是模型不认、还是被折成了别的落点。
// 形如 "reasoning_effort:max" / "thinking_level:high" / "thinking:on" / "off"。
func aiReasoningEffortSent() string {
	ac := aiSnap()
	plan := aiEffortPlanFor(ac.Provider, ac.Model, ac.BaseURL, ac.ReasoningEffort, ac.quirkRead())
	if plan.Field == "" {
		if len(plan.Extra) > 0 {
			return "thinking:on" // 开关型（GLM），没有强度取值
		}
		return "off"
	}
	return plan.Field + ":" + plan.Value
}

// quirkRead 只读版本（值接收者，供快照使用，不会并发写 map）
func (a AIConfig) quirkRead() AIQuirk {
	return a.quirkReadFor(a.Model)
}

// quirkReadFor 读指定模型的怪癖。**怪癖必须按模型名分账**：
// 主模型与"杂活模型"（utility_model）是两个不同的模型，
// 若共用一套，杂活模型报"不接受 temperature"会把主模型的怪癖改成"不发 temperature"——
// 于是主对话也跟着变差，而用户完全看不出是自己填了个便宜模型导致的。
func (a AIConfig) quirkReadFor(model string) AIQuirk {
	if a.Quirks == nil {
		return AIQuirk{}
	}
	if strings.TrimSpace(model) == "" {
		model = a.Model
	}
	return a.Quirks[model]
}

func (a *AIConfig) setQuirk(q AIQuirk) {
	a.setQuirkFor(a.Model, q)
}

// setQuirkFor 把怪癖记到指定模型名下（与 quirkReadFor 成对）。
func (a *AIConfig) setQuirkFor(model string, q AIQuirk) {
	if strings.TrimSpace(model) == "" {
		model = a.Model
	}
	if a.Quirks == nil {
		a.Quirks = map[string]AIQuirk{}
	}
	a.Quirks[model] = q
}

// aiPayload 统一构造请求体：按模型怪癖决定是否携带 temperature / 用哪个 token 字段 / 是否带 tools
func aiPayload(msgs []aiMsg, tools []aiUpstreamTool, q AIQuirk, tempOverride float64, stream bool) map[string]any {
	ac := aiSnap()
	p := map[string]any{"model": ac.Model, "messages": msgs}
	switch q.TempMode {
	case "one":
		p["temperature"] = 1.0
	case "none":
		// 明确不发 temperature
	default:
		if tempOverride >= 0 {
			p["temperature"] = tempOverride
		} else {
			t := ac.Temperature
			// 玩耍模式给一点额外发散：同一套工具、同一份规则，只是嘴放开些。
			// 封顶 0.75 —— 再往上工具参数开始写歪（路径拼错、参数多一个逗号），
			// 而语气收益在 0.7 附近就饱和了。work 模式一字不动。
			if petAIMode() == "play" {
				// 只往上抬、绝不往下压：用户自己设了 0.9 就按 0.9 走，
				// "封顶"管的是这层加成的上限，不是替用户改配置。
				if t < 0.75 {
					if t += 0.15; t > 0.75 {
						t = 0.75
					}
				}
				t = float64(int(t*100+0.5)) / 100 // 0.7500000000001 这种小数别发出去
			}
			p["temperature"] = t
		}
	}
	if q.MaxTokensField == "max_completion_tokens" {
		p["max_completion_tokens"] = ac.MaxTokens
	} else {
		p["max_tokens"] = ac.MaxTokens
	}
	// 思考强度：走集中适配层（ai_effort.go）。
	//
	// 老实现直接把配置值写成 reasoning_effort —— 对 DeepSeek 正确，
	// 对 OpenAI 的 max 档会 400、对 Gemini 兼容层字段名就不对、对 GLM 更是没有这个概念。
	// 现在由 aiEffortPlanFor 决定字段名、取值与配套字段，模型差异不再摊给用户。
	if plan := aiEffortPlanFor(ac.Provider, ac.Model, ac.BaseURL, ac.ReasoningEffort, q); plan.Field != "" || len(plan.Extra) > 0 {
		aiApplyEffort(p, plan)
	}
	if tools != nil && !q.NoTools {
		p["tools"] = tools
	}
	if stream {
		p["stream"] = true
		// DeepSeek 专属：让最后一笔回传 usage（token 用量）。其他自定义服务商不加持，
		// 避免个别实现遇到不认识的字段直接 400。
		if isDeepSeekBase(ac.BaseURL) {
			p["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	return p
}

// isDeepSeekBase 判断 Base URL 是否指向 DeepSeek 官方（余额 / usage 细分接口为 DeepSeek 专有）
func isDeepSeekBase(base string) bool {
	h := urlHostOf(base)
	return h == "api.deepseek.com" || strings.HasSuffix(h, ".deepseek.com")
}

// aiFixParamError 依据上游报错自适应参数（通用规则，不绑定厂商）。
// 返回新的怪癖、是否已调整（可重试）、给用户看的提示。
func aiFixParamError(msg string) (AIQuirk, bool, string) {
	return aiFixParamErrorFor(aiSnap().Model, msg)
}

// aiFixParamErrorFor 同 aiFixParamError，但怪癖记在指定模型名下。
// 杂活模型（utility_model）必须走这个入口，否则会把怪癖写到主模型头上。
func aiFixParamErrorFor(model, msg string) (AIQuirk, bool, string) {
	low := strings.ToLower(msg)
	q := aiSnap().quirkReadFor(model)
	switch {
	// 思考强度的报错要排在最前面判：部分厂商的文案会把它描述成
	// 「未知的思考参数」，不含 temperature 字样；反过来有的实现写
	// "reasoning_effort is not supported"，两者不冲突。
	//
	// **老实现一刀切置 NoReasoningEffort=true，这是错的**：
	// OpenAI/中转网关只认到 high 时，用户选 max 会 400 —— 这种情况下
	// 正确的处置是把 max 降成 high，而不是把整个思考强度关掉。
	// 于是分三步：降档 → 换字段 → 停发，每步都记进 quirk。
	case strings.Contains(low, "reasoning_effort") || strings.Contains(low, "reasoning effort") ||
		strings.Contains(low, "thinking_level") || strings.Contains(low, "thinking level") ||
		strings.Contains(low, "thinking.type"):
		return aiFixEffort(q, low)
	case strings.Contains(low, "temperature"):
		if q.TempMode == "" {
			q.TempMode = "one"
			return q, true, "上游拒绝当前 temperature，已改用 1 重试"
		}
		if q.TempMode == "one" {
			q.TempMode = "none"
			return q, true, "上游仍拒绝 temperature，已改为不发送该参数重试"
		}
		return q, false, ""
	case strings.Contains(low, "max_completion_tokens"):
		if q.MaxTokensField != "max_completion_tokens" {
			q.MaxTokensField = "max_completion_tokens"
			return q, true, "该模型要求用 max_completion_tokens，已自动切换"
		}
		return q, false, ""
	case strings.Contains(low, "max_tokens"):
		if q.MaxTokensField != "max_completion_tokens" {
			q.MaxTokensField = "max_completion_tokens"
			return q, true, "该模型不接受 max_tokens，已改用 max_completion_tokens 重试"
		}
		return q, false, ""
	case strings.Contains(low, "tool") && (strings.Contains(low, "support") || strings.Contains(low, "unsupported") || strings.Contains(low, "not allowed") || strings.Contains(low, "unknown")):
		if !q.NoTools {
			q.NoTools = true
			return q, true, "该模型不支持工具调用，已降级为纯问答（写操作请点界面按钮）"
		}
		return q, false, ""
	}
	return q, false, ""
}

// aiFixEffort 思考强度参数的三跳收敛：降档 → 换字段 → 停发。
//
// ## 为什么必须分三步，而不是直接停发
//
// 同一条「400」背后是三种完全不同的原因，处置方式也不同：
//
//	值不合法    OpenAI 系常见：支持到 high，用户设了 max
//	            → 该降到 high 继续用，关掉等于把一个可用能力掐了
//	字段不认识  兼容层常见：只认 thinking_level，不认 reasoning_effort
//	            → 换个字段名还能用
//	整个不支持  小模型/老模型：没有思考这个概念
//	            → 只能停发
//
// 判据取报错文案里的关键词而不是状态码：三家都回 400，文案却是各自写的。
// 判不准时**先降档**（破坏性最小，且验证过的厂商大多在值上有边界）。
func aiFixEffort(q AIQuirk, low string) (AIQuirk, bool, string) {
	// 已经是「完全不吃」：不再折腾
	if q.NoReasoningEffort {
		return q, false, ""
	}
	// 值非法：降到该家族的上一个可用档
	//
	// 「invalid」单独出现不算值问题——"invalid parameter: reasoning_effort"
	// 说的是字段本身不合法，属于换字段那一类。所以要 value 与 invalid 同时出现，
	// 或者文案里直接列了允许取值。
	hasValueHint := strings.Contains(low, "value") || strings.Contains(low, "取值")
	hasValueErr := strings.Contains(low, "invalid") || strings.Contains(low, "not a valid") ||
		strings.Contains(low, "unrecognized value") || strings.Contains(low, "不合法")
	valueProblem := (hasValueHint && hasValueErr) ||
		strings.Contains(low, "supported values") ||
		strings.Contains(low, "must be one of") ||
		strings.Contains(low, "one of the following")
	if valueProblem {
		switch q.EffortCap {
		case "":
			q.EffortCap = "high"
			return q, true, "该模型不支持所选档位，已按 high 重试（配置值保留）"
		case "high":
			q.EffortCap = "low"
			return q, true, "该模型只接受 low，已按 low 重试"
		}
		q.NoReasoningEffort = true
		return q, true, "该模型不接受任何思考强度取值，已改为不发送"
	}

	fieldProblem := strings.Contains(low, "unrecognized") ||
		strings.Contains(low, "unknown") ||
		strings.Contains(low, "extra") ||
		strings.Contains(low, "not allowed") ||
		strings.Contains(low, "additional") ||
		strings.Contains(low, "unknown field") ||
		strings.Contains(low, "未知")
	if fieldProblem && q.EffortField == "" {
		q.EffortField = "thinking_level"
		return q, true, "该模型不认原字段名，已改用 thinking_level 重试"
	}

	// 剩下的「not supported」类文案：先试换字段，再停发
	if q.EffortField == "" {
		q.EffortField = "thinking_level"
		return q, true, "该模型可能不认原字段名，已改用 thinking_level 重试"
	}
	q.NoReasoningEffort = true
	q.EffortField = ""
	return q, true, "该模型不接受思考强度参数，已改为不发送（其余配置不变）"
}

// 参数自适应的名额上限：**按"修的是哪一类"分别记账**，不是共用一个计数器。
//
// ## 为什么必须分类（真实缺陷，不是洁癖）
//
// temperature 这一个槽位自己就要走两跳："" → "one" → "none"（见 aiFixParamError）。
// 老实现是一个共享计数器 `paramFix < 2`，于是它会把这个槽位的两跳全吃光，
// 后面的 max_tokens / tools 一次机会都没有。
//
// 后果不是"少一次重试"，而是**这类模型永远配不通**：
// 模型若「拒绝 temperature」且「要求 max_completion_tokens」（推理型模型的常见组合），
// 第三跳被拦下 → 每次都把上游 400 原样甩给用户，quirk 也永远学不进去，
// 用户看到的是"这个模型怎么填都用不了"，重试多少次都一样。
//
// 而老代码的注释写的恰恰是「各最多一次」——注释与实现从一开始就不一致。
const aiParamFixMaxPerKind = 2

// aiParamFixMaxEffort 思考强度单独给 3 个名额。
//
// 它是唯一需要走满三跳的槽位（降档 → 换字段 → 停发），共用一个 2 的名额
// 会让「换字段」这一步永远被拦下，于是只认 thinking_level 的兼容层模型
// 每次都把 400 原样甩给用户。
const aiParamFixMaxEffort = 3

// aiQuirkFixKind 这一次自适应动的是哪个参数槽位。
//
// 判据取**快照差异**而不是错误文案：文案是各家厂商自己写的、措辞千变万化，
// 而 AIQuirk 只有四个槽位，改了哪个一目了然（aiFixParamError 每次只改一个）。
func aiQuirkFixKind(before, after AIQuirk) string {
	switch {
	case before.TempMode != after.TempMode:
		return "temp"
	case before.MaxTokensField != after.MaxTokensField:
		return "tokens"
	case before.NoTools != after.NoTools:
		return "tools"
	case before.NoReasoningEffort != after.NoReasoningEffort,
		before.EffortField != after.EffortField,
		before.EffortCap != after.EffortCap:
		return "effort"
	}
	return ""
}

// aiParamFixer 一次对话里各类参数修正已用掉的名额。零值可用。
type aiParamFixer struct{ used map[string]int }

// allow 还能不能再修这一类（kind 为空说明这次没改动任何槽位，不该继续）。
func (f *aiParamFixer) allow(kind string) bool {
	if kind == "" {
		return false
	}
	limit := aiParamFixMaxPerKind
	if kind == "effort" {
		limit = aiParamFixMaxEffort
	}
	return f.used[kind] < limit
}

// take 记一次账（调用前须先 allow）。
func (f *aiParamFixer) take(kind string) {
	if f.used == nil {
		f.used = map[string]int{}
	}
	f.used[kind]++
}

// aiProviderPreset 服务商预置：新增服务商/模型只需更新此列表；任意服务商都可用「自定义」手填。
//
// ## 为什么预设不能落后于厂商
//
// 硬编码的预设列表是「厂商当前在售模型」的快照，**厂商改名或下架后它不会自己更新**，
// 而用户从下拉里点一个失效的名字会直接吃 400。
//
// 真实踩过：预设写着 `deepseek-chat` / `deepseek-reasoner`，
// 而这两个别名 DeepSeek 已于 **2026-07-24 停用**（过渡期内的对应关系是
// chat→非思考模式、reasoner→思考模式，两者**都指向 v4-flash**）。
// 用户实际配的 `deepseek-flash` 是对的、能跑 —— 只有这份预设是过期的。
//
// **所以预设里的每个名字都要在使用前核实一次**，不能凭印象写。
// 用户也可以用「拉取模型列表」取服务商实时返回的真值（见 handleAIModels）——
// 预设只是省一步输入，不是权威来源。
type aiProviderPreset struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	BaseURL string   `json:"base_url"`
	Models  []string `json:"models"`
	// Icon 已无消费方：前端自绘下拉的官方品牌图标走内联 SVG（见 aiProviderPresets
	// 注释）。字段仅为 JSON 兼容保留，别再往里填 emoji。
	Icon string `json:"icon,omitempty"`
	// Note 给前端的一句话说明。厂商有「思考模式是请求参数而非独立模型」
	// 这类概念时必须讲清，否则用户会以为下拉框里少了一个模型。
	//
	// **内容用中文原文，前端走 t() 翻译** —— 服务端直出中文会让英文界面露中文。
	Note string `json:"note,omitempty"`
}

// aiProviderPresets 服务商预置表（2026-10-23 核实）。
//
// 图标不在这里：前端自绘下拉用内联 SVG 官方品牌标（tools/brand-icons/*.svg
// 经 brand_icons_build.py 注入 web/index.html 的 AI_PROV_ICONS），后端 Icon
// 字段已无消费方——保留字段只为 JSON 兼容，别再往里填 emoji。
//
// 模型名核实来源：
//   - DeepSeek：现行 deepseek-flash / deepseek-v4-pro（chat/reasoner 已停用，见 retiredModels）
//   - OpenAI：developers.openai.com/api/docs/models —— 现行旗舰线 GPT-5.6
//     （sol/terra/luna 三档），文档示例仍用 gpt-5.2
//   - GLM：docs.bigmodel.cn —— 2026-10-23 核实：现行旗舰 GLM-5.3 / GLM-5.3-Flash
//     （免费档），glm-4.7 仍在售；4.5-air 及更早不再预置，靠「拉取模型列表」取全量
//   - Kimi：platform.moonshot.cn/docs/models —— kimi-k3 现行旗舰；k2 系列、
//     moonshot-v1 系列、kimi-latest 已于 2026 年停用（见 retiredModels）
//   - Grok：docs.x.ai —— grok-4.7 现行旗舰；grok-3/grok-4 旧 slug 已退役（重定向到 4.3）
//   - Gemini：ai.google.dev/gemini-api/docs/openai —— 官方 OpenAI 兼容层
//     （base 以 /openai/ 结尾），文档示例用 gemini-3.8-flash
//
// Claude 故意不在列：Anthropic 是另一套协议（/v1/messages + x-api-key +
// 独立 SSE 事件格式），本产品全链路按 OpenAI chat/completions 实现，
// 要支持得加协议适配层——用户拍板暂不考虑，仍可经 OpenAI 兼容网关中转。
var aiProviderPresets = []aiProviderPreset{
	{
		ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com",
		Models: []string{"deepseek-flash", "deepseek-v4-pro"},
	},
	{
		ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1",
		Models: []string{"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"},
	},
	{
		ID: "glm", Name: "GLM 智谱", BaseURL: "https://open.bigmodel.cn/api/paas/v4",
		Models: []string{"glm-5.3", "glm-5.3-flash", "glm-4.7"},
		// Note 不设：思考模式说明用户明确不要在前端展示（2026-10-23）；
		// Note 机制保留，哪个服务商确需说明再加。
	},
	{
		ID: "kimi", Name: "Kimi 月之暗面", BaseURL: "https://api.moonshot.cn/v1",
		Models: []string{"kimi-k3", "kimi-k2.7-code", "kimi-k2.6"},
	},
	{
		ID: "grok", Name: "Grok xAI", BaseURL: "https://api.x.ai/v1",
		Models: []string{"grok-4.7", "grok-4.3"},
	},
	{
		ID: "gemini", Name: "Gemini Google", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/",
		Models: []string{"gemini-3.8-flash"},
	},
	{"custom", "自定义", "", nil, "", ""},
}

func handleAIProviders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"providers": aiProviderPresets})
}

// urlHostOf 提取 URL 的 host（小写）；解析失败或无 host 返回空串
func urlHostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}

// handleAIBalance 查询 DeepSeek 账户余额（GET /api/ai/balance）。
// 余额接口是 DeepSeek 专有：Base URL 不是 DeepSeek 官方时直接返回 supported=false，
// 前端显示灰字「仅 DeepSeek 支持」，不报错。Key 在后端（DPAPI），只在此代理调用，
// 永不回传前端——响应里只有余额数值与币种。
func handleAIBalance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	ac := aiSnap()
	// Enabled 判断（v3.3）：AI 总开关关着时不该替用户去问上游余额——
	// 用户关掉 AI 就是要求"别再出网"，每 10 分钟的前端静默刷新不能违背它。
	if !ac.Enabled || !isDeepSeekBase(ac.BaseURL) || ac.APIKey == "" {
		_ = json.NewEncoder(w).Encode(map[string]any{"supported": false})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(strings.TrimSpace(ac.BaseURL), "/")+"/user/balance", nil)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"supported": true, "ok": false, "error": err.Error()})
		return
	}
	req.Header.Set("Authorization", "Bearer "+ac.APIKey)
	resp, err := httpShort.Do(req)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"supported": true, "ok": false, "error": err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		_ = json.NewEncoder(w).Encode(map[string]any{"supported": true, "ok": false, "error": fmt.Sprintf("HTTP %d", resp.StatusCode)})
		return
	}
	var bj struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency     string `json:"currency"`
			TotalBalance string `json:"total_balance"`
		} `json:"balance_infos"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&bj); err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"supported": true, "ok": false, "error": err.Error()})
		return
	}
	cur, total := "", ""
	if len(bj.BalanceInfos) > 0 {
		cur, total = bj.BalanceInfos[0].Currency, bj.BalanceInfos[0].TotalBalance
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"supported": true, "ok": true, "available": bj.IsAvailable, "currency": cur, "total": total})
}

// handleAIModels 代理服务商的 GET /models（在线拉取在售模型，天然跟随官方更新）。
// 安全约束：API Key 只在与「已保存的 Base URL」同 host 时附带——防止用户被诱导
// 填一个恶意"自定义服务商"地址后，一点拉取列表就把密钥发往陌生域名。
func handleAIModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var body struct {
		BaseURL string `json:"base_url"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	acModels := aiSnap()
	base := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if base == "" {
		base = strings.TrimRight(acModels.BaseURL, "/")
	}
	attachKey := urlHostOf(base) != "" && urlHostOf(base) == urlHostOf(acModels.BaseURL)
	// 兼容两种填法：base 或完整 endpoint（与 modelsEndpoint 保持同一套规则）
	probe := AIConfig{BaseURL: base}
	modelsURL := probe.modelsEndpoint()
	req, err := http.NewRequest("GET", modelsURL, nil)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if attachKey {
		req.Header.Set("Authorization", "Bearer "+acModels.keyPlain())
	}
	resp, err := httpShort.Do(req)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		hint := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if resp.StatusCode == 401 && !attachKey {
			hint += "：该地址与当前保存的服务商不一致，未附带 API Key（防止密钥发往陌生域名）。请先在配置中保存该 Base URL，再拉取模型列表。"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": hint, "key_attached": attachKey})
		return
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "响应解析失败：" + err.Error()})
		return
	}
	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "models": ids})
}

// aiCfgMu 保护 cfg.AI：配置接口（HTTP 写）与对话循环（多 goroutine 读）会并发访问，
// 实测 -race 可复现 DATA RACE（handleAIConfig 写 vs aiRunLoop 读）。
var aiCfgMu sync.RWMutex

// aiSnap 返回 AI 配置快照（值拷贝）。读方一律用它，避免与写方竞争。
//
// **Quirks 必须深拷贝**：AIConfig 是值类型，但 Quirks 是 map —— 值拷贝只拷了
// map 头，底层数组还是共享的。quirkRead() 在快照上无锁读这张 map，而
// aiMutate→setQuirk 在写锁里写同一张：并发 map read and map write 是 Go
// 运行时 fatal（不可 recover），一次对话 + 一次配置保存就能把进程打死。
// （AIQuirk 本身是纯值，浅一层拷贝就够。）
func aiSnap() AIConfig {
	aiCfgMu.RLock()
	defer aiCfgMu.RUnlock()
	if cfg.AI == nil {
		return AIConfig{}
	}
	snap := *cfg.AI
	if len(cfg.AI.Quirks) > 0 {
		q := make(map[string]AIQuirk, len(cfg.AI.Quirks))
		for k, v := range cfg.AI.Quirks {
			q[k] = v
		}
		snap.Quirks = q
	}
	return snap
}

// aiMutate 在写锁内修改 AI 配置
func aiMutate(fn func(*AIConfig)) {
	aiCfgMu.Lock()
	defer aiCfgMu.Unlock()
	if cfg.AI == nil {
		cfg.AI = &AIConfig{}
	}
	fn(cfg.AI)
}

func (a AIConfig) ready() bool {
	return a.Enabled && a.APIKey != "" && a.BaseURL != "" && a.Model != ""
}

// endpoint 兼容两种常见填法：
//
//	https://api.x.com/v1                    -> https://api.x.com/v1/chat/completions
//	https://api.x.com/v1/chat/completions   -> 原样使用（避免重复拼接导致 url.not_found）
func (a AIConfig) endpoint() string {
	u := strings.TrimRight(strings.TrimSpace(a.BaseURL), "/")
	if strings.HasSuffix(u, "/chat/completions") || strings.HasSuffix(u, "/completions") {
		return u
	}
	return u + "/chat/completions"
}

// modelsEndpoint 由 Base URL 推导 /models 地址（拉取模型列表用），同样兼容两种填法
func (a AIConfig) modelsEndpoint() string {
	u := strings.TrimRight(strings.TrimSpace(a.BaseURL), "/")
	u = strings.TrimSuffix(u, "/chat/completions")
	u = strings.TrimSuffix(u, "/completions")
	return u + "/models"
}

func (a AIConfig) keyPlain() string {
	if p, err := platform.DPAPIUnprotect(a.APIKey); err == nil {
		return p
	}
	return a.APIKey // 兼容未加密的历史配置
}

func handleAIConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method == http.MethodGet {
		writeAIConfig(w)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var body struct {
		// Enabled 用指针而不是 bool：其它字段都遵循"空值不覆盖"，
		// 而 bool 的零值 false 没法区分"用户要关掉"和"这次没带这个字段"。
		// 用 bool 的话，任何一次局部保存（脚本、将来的局部更新前端）
		// 都会把 AI 助手静默关掉——本项目就被这样误关过一次。
		Enabled     *bool    `json:"enabled"`
		Provider    string   `json:"provider"`
		BaseURL     string   `json:"base_url"`
		APIKey      string   `json:"api_key"`
		Model       string   `json:"model"`
		Temperature *float64 `json:"temperature"`
		// ReasoningEffort 用指针：空串是合法提交（= 不发送、回到模型默认），
		// 按其它字符串字段的"空值不覆盖"处理会让这个选项一旦选过就再也退不回去。
		ReasoningEffort *string `json:"reasoning_effort"`
		// MemoryEnabled 同样用指针：记忆层开关被误关掉和 Enabled 是同一类事故
		// （局部保存把总开关抹成 false），必须显式传才改。
		MemoryEnabled *bool `json:"memory_enabled"`
		// UtilityModel 用指针是为了区分「没传」和「要清空」：
		// 这是个可选的文本框，用户把填过的值删掉就是要回到"跟主模型一样"，
		// 若按其它字符串字段的"空值不覆盖"处理，这一项一旦填过就再也改不回头。
		UtilityModel *string `json:"utility_model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "参数错误", 400)
		return
	}
	if body.Provider == "" && body.BaseURL == "" && body.APIKey == "" &&
		body.Model == "" && body.Temperature == nil && body.Enabled == nil &&
		body.MemoryEnabled == nil && body.UtilityModel == nil && body.ReasoningEffort == nil {
		// 空提交直接当读操作处理：绝不允许"什么都没传"覆盖掉已存配置。
		writeAIConfig(w)
		return
	}
	aiMutate(func(a *AIConfig) {
		if body.Enabled != nil {
			a.Enabled = *body.Enabled
		}
		if body.MemoryEnabled != nil {
			a.MemoryEnabled = *body.MemoryEnabled
		}
		if body.UtilityModel != nil {
			// 传了就以传入值为准（空串 = 清空，回到"跟主模型一样"）
			a.UtilityModel = strings.TrimSpace(*body.UtilityModel)
		}
		if body.ReasoningEffort != nil {
			// 传了就以传入值为准（空串 = 不发送），归一化与配置加载同一入口
			a.ReasoningEffort = normalizeReasoningEffort(*body.ReasoningEffort)
		}
		if strings.TrimSpace(body.Provider) != "" {
			a.Provider = strings.TrimSpace(body.Provider)
		}
		if strings.TrimSpace(body.BaseURL) != "" {
			a.BaseURL = strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
		}
		if strings.TrimSpace(body.Model) != "" {
			a.Model = strings.TrimSpace(body.Model)
		}
		if strings.TrimSpace(body.APIKey) != "" {
			a.APIKey = protectIfPlain(strings.TrimSpace(body.APIKey)) // DPAPI 加密落盘
		}
		if body.Temperature != nil && *body.Temperature >= 0 {
			a.Temperature = *body.Temperature
		}
		if a.Temperature <= 0 && body.Temperature == nil {
			// 保持历史默认；0 视为未设置时用 0.3
			a.Temperature = 0.3
		}
		saveExternalConfig(cfg)
	})
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// writeAIConfig 输出 AI 配置（key 只给掩码，绝不回传明文）。
func writeAIConfig(w http.ResponseWriter) {
	ac := aiSnap()
	masked := ""
	if k := ac.keyPlain(); len(k) > 8 {
		masked = k[:4] + "****" + k[len(k)-4:]
	} else if k != "" {
		masked = "****"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled": ac.Enabled, "provider": ac.Provider, "base_url": ac.BaseURL,
		"model": ac.Model, "key_set": ac.APIKey != "", "key_masked": masked,
		"temperature": ac.Temperature, "max_tokens": ac.MaxTokens,
		"reasoning_effort": ac.ReasoningEffort,
		"memory_enabled":   ac.MemoryEnabled,
		// utility_model 是"配置值"而不是"生效值"：空串在界面上表示
		// "留空 = 用主模型"，让前端自己按同一条规则展示，别在两处各算一遍。
		"utility_model": ac.UtilityModel,
		"quirk":         ac.quirkRead(),
		// effort_plan 是"这个档在当前模型上到底会变成什么"——集中适配层
		// 替用户做的翻译必须可见，否则用户换模型后只能靠猜为什么效果变了。
		"effort_plan": effortPlanJSON(ac),
	})
}

// effortPlanJSON 把当前模型、当前档位的落点摊平成前端能直接显示的一行。
// raw（字段名 + 取值）单独给出，前端放 title——界面上只说结论，
// "reasoning_effort" 这类参数名对用户是无意义的噪音，排查时才需要。
func effortPlanJSON(ac AIConfig) map[string]any {
	plan := aiEffortPlanFor(ac.Provider, ac.Model, ac.BaseURL, ac.ReasoningEffort, ac.quirkRead())
	raw := ""
	if plan.Field != "" {
		raw = plan.Field + ": " + plan.Value
	} else if len(plan.Extra) > 0 {
		raw = "thinking: enabled"
	}
	return map[string]any{
		"family": plan.Family,
		"field":  plan.Field,
		"value":  plan.Value,
		"extra":  plan.Extra,
		"note":   plan.Note,
		"raw":    raw,
		"active": plan.Field != "" || len(plan.Extra) > 0,
	}
}

func handleAITest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	acReady := aiSnap()
	if !acReady.ready() {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "请先填写 API Key 并启用"})
		return
	}
	start := time.Now()
	_, err := aiCallLLM([]aiMsg{{Role: "user", Content: "回复 ok"}}, nil)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": firstLines(err.Error(), 300), "latency_ms": lat})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "latency_ms": lat})
}
