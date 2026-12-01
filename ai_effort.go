package main

import "strings"

// 思考强度集中适配层。
//
// ## 为什么要有这一层
//
// 用户在设置页只看见一个「思考强度」开关（低 / 标准 / 最高，空=跟随模型默认），
// 但同一个概念在不同模型上不是同一个参数：
//
//	DeepSeek   顶层 reasoning_effort，取值 low/high/max
//	OpenAI     reasoning_effort，取值到 high（更高档叫 xhigh）
//	Gemini     兼容层用 thinking_level（minimal/low/medium/high）
//	GLM        没有强度概念，只有 thinking.type = enabled/disabled
//	Kimi/Grok  未逐一端点核实，先按 reasoning_effort 发，错了自适应
//
// 如果让用户自己按模型填参数名，等于把厂商差异摊到用户脸上——换个模型就得
// 重学一遍怎么配。所以这里是「语义 → 落点」的翻译层：配置里永远只有
// low/high/max 三个值，落到哪个字段、哪个取值由这一层决定。
//
// ## 边界（必须诚实）
//
// 只有 DeepSeek / OpenAI / Gemini 兼容层的落点有文档背书；GLM 只做到开/关；
// Kimi / Grok / 自定义网关一律按 reasoning_effort 发，遇到 400 由
// aiFixParamErrorFor 的 effort 分支降档、换字段、最后停发，并把结果记进
// AIQuirk（按模型名），下次同一模型直接走学到的落点。
//
// 也就是说：**这层的正确性来自「映射表 + 错误收敛」两条腿**，
// 不假设自己对每家厂商的参数猜得准。

// aiEffortPlan 一次请求实际要怎么发思考强度。
type aiEffortPlan struct {
	// Field 请求体里的字段名；空表示这次不发任何思考参数。
	Field string
	// Value Field 对应的取值（thinking.type 这种开关型没有取值，留空）。
	Value string
	// Extra 需要一并发送的配套字段（如 GLM 的 thinking 对象）。
	Extra map[string]any
	// Family 判定出的模型家族（deepseek/openai/gemini/glm/kimi/grok/custom）。
	Family string
	// Note 给人看的一句话：这个档在这个模型上到底变成了什么。
	Note string
}

// aiEffortFamily 判定模型家族：模型名前缀优先于服务商预置。
//
// 为什么模型名优先：用户常用「自定义」接中转网关，Provider 会停在 custom，
// 但模型名仍是 gpt-5.6 / gemini-3.8 这类真名，按名字判更准。
func aiEffortFamily(provider, model, baseURL string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "deepseek"):
		return "deepseek"
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"),
		strings.HasPrefix(m, "o4"), strings.HasPrefix(m, "chatgpt"):
		return "openai"
	case strings.HasPrefix(m, "gemini"):
		return "gemini"
	case strings.HasPrefix(m, "glm"), strings.HasPrefix(m, "chatglm"):
		return "glm"
	case strings.HasPrefix(m, "kimi"), strings.HasPrefix(m, "moonshot"):
		return "kimi"
	case strings.HasPrefix(m, "grok"):
		return "grok"
	}
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "deepseek":
		return "deepseek"
	case "openai":
		return "openai"
	case "gemini":
		return "gemini"
	case "glm":
		return "glm"
	case "kimi":
		return "kimi"
	case "grok":
		return "grok"
	}
	// 兜底再看 host：Provider 是 custom 时这是最后一层线索
	h := urlHostOf(baseURL)
	switch {
	case strings.Contains(h, "deepseek"):
		return "deepseek"
	case strings.Contains(h, "openai"):
		return "openai"
	case strings.Contains(h, "googleapis"):
		return "gemini"
	case strings.Contains(h, "bigmodel"):
		return "glm"
	case strings.Contains(h, "moonshot"):
		return "kimi"
	case strings.Contains(h, "x.ai"):
		return "grok"
	}
	return "custom"
}

// aiEffortCapRank 把档位折成可比较的强弱序号，用于「该模型最高支持到哪」的封顶。
func aiEffortCapRank(v string) int {
	switch v {
	case "low", "minimal":
		return 1
	case "medium":
		return 2
	case "high", "xhigh":
		return 3
	case "max":
		return 4
	}
	return 0
}

// aiEffortPlanFor 把配置里的标准档落到具体模型上。
//
// level 是配置值（low/high/max，空=不发送）；q 是该模型学到的怪癖，
// 其中 EffortField / EffortCap 是错误收敛的产物，优先级高于映射表——
// 上游亲口说的，比文档更可信。
func aiEffortPlanFor(provider, model, baseURL, level string, q AIQuirk) aiEffortPlan {
	fam := aiEffortFamily(provider, model, baseURL)
	plan := aiEffortPlan{Family: fam}

	// 显式关闭：不发送，靠模型默认
	if level == "" {
		plan.Note = ""
		return plan
	}
	// 学过「这个模型完全不吃这个参数」：不再发
	if q.NoReasoningEffort {
		plan.Note = "该模型已确认不接受思考强度参数，当前不发送"
		return plan
	}

	// 学过「最高只能到某档」：先封顶，再交给家族映射
	if q.EffortCap != "" && aiEffortCapRank(level) > aiEffortCapRank(q.EffortCap) {
		level = q.EffortCap
	}

	switch fam {
	case "deepseek":
		// 官方三档与配置值一一对应，不需要翻译
		plan.Field, plan.Value = "reasoning_effort", level
		plan.Note = "按 DeepSeek reasoning_effort 发送"

	case "openai":
		// OpenAI 的顶档是 high（更强的叫 xhigh，稳定性未验证，不主动使用）
		plan.Field = "reasoning_effort"
		plan.Value = level
		if level == "max" {
			plan.Value = "high"
			plan.Note = "该模型最高到 high，max 已按 high 发送"
		} else {
			plan.Note = "按 OpenAI reasoning_effort 发送"
		}

	case "gemini":
		// 兼容层用 thinking_level，取值集合不同名
		plan.Field = "thinking_level"
		plan.Value = level
		if level == "max" {
			plan.Value = "high"
			plan.Note = "该模型最高到 high，max 已按 high 发送"
		} else {
			plan.Note = "按 Gemini thinking_level 发送"
		}

	case "glm":
		// GLM 没有强度档，只有开/关：低档不强开思考，高档开
		if level == "low" {
			plan.Note = "该模型只有思考开关，低档按默认（不强制开启）"
			return plan
		}
		plan.Extra = map[string]any{"thinking": map[string]any{"type": "enabled"}}
		plan.Note = "该模型只有思考开关，已按开启发送"

	default:
		// kimi / grok / custom / 未知：先按最通用的 reasoning_effort 发。
		// 错了由 aiFixParamErrorFor 的 effort 分支降档 → 换字段 → 停发。
		plan.Field, plan.Value = "reasoning_effort", level
		plan.Note = "按 reasoning_effort 发送（该模型未逐一核实，失败会自动收敛）"
	}

	// 错误收敛学到的字段名覆盖一切（含 GLM 走 thinking_level 这类换字段的结果）
	if q.EffortField != "" {
		plan.Field, plan.Value = q.EffortField, level
		if q.EffortField == "thinking_level" && level == "max" {
			plan.Value = "high"
		}
		plan.Extra = nil
		plan.Note = "已按上游反馈改用 thinking_level"
	}
	return plan
}

// aiApplyEffort 把计划写进请求体。
func aiApplyEffort(p map[string]any, plan aiEffortPlan) {
	if plan.Field != "" {
		p[plan.Field] = plan.Value
	}
	for k, v := range plan.Extra {
		p[k] = v
	}
}
