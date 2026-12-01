package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// TestEffortFamily 家族判定：模型名前缀 > 服务商 > Base URL 主机。
func TestEffortFamily(t *testing.T) {
	cases := []struct {
		provider, model, base, want string
	}{
		{"deepseek", "deepseek-flash", "https://api.deepseek.com", "deepseek"},
		{"openai", "gpt-5.6-sol", "https://api.openai.com/v1", "openai"},
		{"gemini", "gemini-3.8-flash", "https://generativelanguage.googleapis.com/v1beta/openai/", "gemini"},
		{"glm", "glm-5.3", "https://open.bigmodel.cn/api/paas/v4", "glm"},
		{"kimi", "kimi-k3", "https://api.moonshot.cn/v1", "kimi"},
		// 自定义网关：Provider 停在 custom，靠模型名认出真身
		{"custom", "gpt-5.6-terra", "https://my-relay.example.com/v1", "openai"},
		// 模型名也不认识，再看主机
		{"custom", "some-model", "https://relay.deepseek.com/v1", "deepseek"},
		{"custom", "whatever", "https://nowhere.example.com", "custom"},
	}
	for _, c := range cases {
		if got := aiEffortFamily(c.provider, c.model, c.base); got != c.want {
			t.Errorf("aiEffortFamily(%q,%q,%q) = %q, want %q", c.provider, c.model, c.base, got, c.want)
		}
	}
}

// TestEffortPlanPerFamily 同一个档位在不同模型上落到各自的字段与取值。
func TestEffortPlanPerFamily(t *testing.T) {
	cases := []struct {
		name, provider, model, base, level string
		q                                  AIQuirk
		wantField, wantValue               string
		wantExtra                          bool
	}{
		// DeepSeek 三档原样
		{"deepseek max", "deepseek", "deepseek-flash", "https://api.deepseek.com", "max", AIQuirk{}, "reasoning_effort", "max", false},
		{"deepseek low", "deepseek", "deepseek-v4-pro", "https://api.deepseek.com", "low", AIQuirk{}, "reasoning_effort", "low", false},
		// OpenAI 顶档 high，max 要折
		{"openai max", "openai", "gpt-5.6-sol", "https://api.openai.com/v1", "max", AIQuirk{}, "reasoning_effort", "high", false},
		{"openai high", "openai", "gpt-5.6-sol", "https://api.openai.com/v1", "high", AIQuirk{}, "reasoning_effort", "high", false},
		// Gemini 兼容层换字段名
		{"gemini high", "gemini", "gemini-3.8-flash", "https://generativelanguage.googleapis.com/v1beta/openai/", "high", AIQuirk{}, "thinking_level", "high", false},
		{"gemini max", "gemini", "gemini-3.8-flash", "https://generativelanguage.googleapis.com/v1beta/openai/", "max", AIQuirk{}, "thinking_level", "high", false},
		// GLM 只有开关：高档开，低档不强制
		{"glm high", "glm", "glm-5.3", "https://open.bigmodel.cn/api/paas/v4", "high", AIQuirk{}, "", "", true},
		{"glm low", "glm", "glm-5.3", "https://open.bigmodel.cn/api/paas/v4", "low", AIQuirk{}, "", "", false},
		// 未知模型：先发 reasoning_effort，靠错误收敛
		{"custom high", "custom", "whatever", "https://nowhere.example.com", "high", AIQuirk{}, "reasoning_effort", "high", false},
		// 学过「完全不吃」：什么都不发
		{"learned off", "deepseek", "deepseek-flash", "https://api.deepseek.com", "max", AIQuirk{NoReasoningEffort: true}, "", "", false},
		// 学过「最高只到 high」：max 自动封顶
		{"learned cap", "custom", "whatever", "https://nowhere.example.com", "max", AIQuirk{EffortCap: "high"}, "reasoning_effort", "high", false},
		// 学过「要换字段」：覆盖映射表
		{"learned field", "custom", "whatever", "https://nowhere.example.com", "high", AIQuirk{EffortField: "thinking_level"}, "thinking_level", "high", false},
	}
	for _, c := range cases {
		plan := aiEffortPlanFor(c.provider, c.model, c.base, c.level, c.q)
		if plan.Field != c.wantField {
			t.Errorf("%s: field = %q, want %q", c.name, plan.Field, c.wantField)
		}
		if plan.Value != c.wantValue {
			t.Errorf("%s: value = %q, want %q", c.name, plan.Value, c.wantValue)
		}
		if gotExtra := len(plan.Extra) > 0; gotExtra != c.wantExtra {
			t.Errorf("%s: extra 存在 = %v, want %v", c.name, gotExtra, c.wantExtra)
		}
	}
}

// TestEffortPlanEmptyLevelIsOff 空档位不发送任何思考参数。
func TestEffortPlanEmptyLevelIsOff(t *testing.T) {
	for _, fam := range []struct{ p, m, b string }{
		{"deepseek", "deepseek-flash", "https://api.deepseek.com"},
		{"openai", "gpt-5.6-sol", "https://api.openai.com/v1"},
		{"glm", "glm-5.3", "https://open.bigmodel.cn/api/paas/v4"},
	} {
		plan := aiEffortPlanFor(fam.p, fam.m, fam.b, "", AIQuirk{})
		if plan.Field != "" || len(plan.Extra) > 0 {
			t.Errorf("%s: 空档位不该发送任何参数，得到 %+v", fam.p, plan)
		}
	}
}

// TestEffortPayloadWiring 计划必须真的写进请求体（不只是结构体里对）。
func TestEffortPayloadWiring(t *testing.T) {
	restore := withTempConfig(t, AIConfig{
		Enabled: true, Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/",
		Model: "gemini-3.8-flash", APIKey: "sk-test", ReasoningEffort: "high", MaxTokens: 4096,
	})
	defer restore()
	p := aiPayload(nil, nil, AIQuirk{}, -1, false)
	if v, ok := p["thinking_level"]; !ok || v != "high" {
		t.Fatalf("Gemini 应发 thinking_level=high，实际 %v (存在=%v)", v, ok)
	}
	if _, ok := p["reasoning_effort"]; ok {
		t.Fatal("Gemini 不该再发 reasoning_effort")
	}
}

// TestEffortPayloadGLM 开关型模型发 thinking 对象而不是强度字段。
func TestEffortPayloadGLM(t *testing.T) {
	restore := withTempConfig(t, AIConfig{
		Enabled: true, Provider: "glm", BaseURL: "https://open.bigmodel.cn/api/paas/v4",
		Model: "glm-5.3", APIKey: "sk-test", ReasoningEffort: "high", MaxTokens: 4096,
	})
	defer restore()
	p := aiPayload(nil, nil, AIQuirk{}, -1, false)
	th, ok := p["thinking"].(map[string]any)
	if !ok || th["type"] != "enabled" {
		t.Fatalf("GLM 应发 thinking.type=enabled，实际 %v", p["thinking"])
	}
	if _, ok := p["reasoning_effort"]; ok {
		t.Fatal("GLM 不该发 reasoning_effort（它没有强度概念）")
	}
}

// TestEffortFixThreeHops 三步收敛：降档 → 换字段 → 停发。
func TestEffortFixThreeHops(t *testing.T) {
	// 跳 1、2：值非法，逐级降档
	q, changed, note := aiFixEffort(AIQuirk{}, "invalid value for reasoning_effort: supported values are low, medium, high")
	if !changed || q.EffortCap != "high" || note == "" {
		t.Fatalf("第一跳应把上限降到 high，得到 changed=%v q=%+v", changed, q)
	}
	q, changed, _ = aiFixEffort(q, "invalid value for reasoning_effort")
	if !changed || q.EffortCap != "low" {
		t.Fatalf("第二跳应把上限降到 low，得到 %+v", q)
	}
	q, changed, _ = aiFixEffort(q, "invalid value for reasoning_effort: supported values are low")
	if !changed || !q.NoReasoningEffort {
		t.Fatalf("第三跳应停发，得到 %+v", q)
	}
	if _, changed, _ = aiFixEffort(q, "reasoning_effort invalid"); changed {
		t.Fatal("停发后不应再反复修")
	}
}

// TestEffortFixFieldSwap 字段不认识的报错要换字段，而不是直接关掉。
func TestEffortFixFieldSwap(t *testing.T) {
	// 老实现这里会直接置 NoReasoningEffort —— 那等于把一个可能可用的
	// 兼容层模型判死刑；正确做法是先换字段再试。
	q, changed, note := aiFixEffort(AIQuirk{}, "Unrecognized request argument supplied: reasoning_effort")
	if !changed || q.NoReasoningEffort || q.EffortField != "thinking_level" {
		t.Fatalf("应先换字段而不是停发，得到 changed=%v q=%+v", changed, q)
	}
	if note == "" {
		t.Fatal("应给用户一句可读的提示")
	}
	// 换了字段还不行，才停发
	q, changed, _ = aiFixEffort(q, "Unrecognized request argument supplied: thinking_level")
	if !changed || !q.NoReasoningEffort {
		t.Fatalf("换字段仍失败应停发，得到 %+v", q)
	}
}

// TestEffortFixAmbiguousNotSupported 「not supported」这类模糊文案先换字段。
func TestEffortFixAmbiguousNotSupported(t *testing.T) {
	q, changed, _ := aiFixEffort(AIQuirk{}, "reasoning_effort is not supported for this model")
	if !changed || q.EffortField != "thinking_level" || q.NoReasoningEffort {
		t.Fatalf("模糊文案应先试换字段，得到 %+v", q)
	}
}

// TestEffortPlanExposedToUI /api/ai/config 必须把落点告诉前端——
// 设置页「实际发送」那一行就靠它，后端算了但不下发等于没做。
func TestEffortPlanExposedToUI(t *testing.T) {
	restore := withTempConfig(t, AIConfig{
		Provider: "gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/",
		Model: "gemini-3.8-flash", ReasoningEffort: "max",
	})
	defer restore()
	rec := httptest.NewRecorder()
	handleAIConfig(rec, httptest.NewRequest("GET", "/api/ai/config", nil))
	var out struct {
		EffortPlan struct {
			Family string `json:"family"`
			Field  string `json:"field"`
			Value  string `json:"value"`
			Note   string `json:"note"`
			Active bool   `json:"active"`
		} `json:"effort_plan"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if !out.EffortPlan.Active || out.EffortPlan.Field != "thinking_level" || out.EffortPlan.Value != "high" {
		t.Fatalf("落点应下发 thinking_level=high，实际 %+v", out.EffortPlan)
	}
	if out.EffortPlan.Note == "" {
		t.Fatal("落点必须有说明文案，否则界面上是一行空白")
	}
}

// TestEffortSentLog 日志里的实际落点要能区分「没发」和「折成了别的」。
func TestEffortSentLog(t *testing.T) {
	restore := withTempConfig(t, AIConfig{
		Provider: "openai", BaseURL: "https://api.openai.com/v1",
		Model: "gpt-5.6-sol", ReasoningEffort: "max",
	})
	defer restore()
	if got := aiReasoningEffortSent(); got != "reasoning_effort:high" {
		t.Fatalf("OpenAI 的 max 应记成 reasoning_effort:high，实际 %q", got)
	}
	aiMutate(func(a *AIConfig) { a.ReasoningEffort = "" })
	if got := aiReasoningEffortSent(); got != "off" {
		t.Fatalf("空档位应记成 off，实际 %q", got)
	}
}
