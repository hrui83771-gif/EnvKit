package main

// ai_paramfix_test.go —— 参数自适应的名额必须按类别分账
//
// ## 这个文件锁的是什么缺陷
//
// 老实现是一个共享计数器（`paramFix < 2`），而 temperature 一个槽位自己就要走两跳：
//
//	""  --(上游拒 temperature)-->  "one"  --(还是拒)-->  "none"
//
// 两跳正好把名额吃满。于是「拒绝 temperature」且「要求 max_completion_tokens」
// 的推理型模型（这是很常见的组合）第三跳被拦下 —— 上游 400 原样甩给用户，
// quirk 永远学不进去，表现为"这个模型怎么配都用不了"。
//
// 而老代码那行的注释写的是「各最多一次」：注释与实现从一开始就不一致，
// 且循环里的这个上限**从来没有测试**（intent_test.go 只测了纯函数 aiFixParamError 的三个分支）。
//
// ## 为什么测纯函数就够
//
// 要真跑那个场景得模拟上游连续返回 400，测试会变成"测 http 桩"而不是测判据。
// 名额判定与类别识别都是纯函数，把三跳的真实错误文案串起来跑一遍，
// 就已经覆盖了"共享计数器会死在哪一步"这个判据本身。

import "testing"

// TestQuirkFixKindIdentifiesSlot 类别识别：靠快照差异，不靠错误文案。
func TestQuirkFixKindIdentifiesSlot(t *testing.T) {
	base := AIQuirk{}
	cases := []struct {
		name  string
		after AIQuirk
		want  string
	}{
		{"temperature 被改", AIQuirk{TempMode: "one"}, "temp"},
		{"token 字段被改", AIQuirk{MaxTokensField: "max_completion_tokens"}, "tokens"},
		{"工具被关", AIQuirk{NoTools: true}, "tools"},
		{"没改动", AIQuirk{}, ""},
	}
	for _, c := range cases {
		if got := aiQuirkFixKind(base, c.after); got != c.want {
			t.Errorf("%s：aiQuirkFixKind = %q，期望 %q", c.name, got, c.want)
		}
	}
}

// TestParamFixerBudgetIsPerKind **核心回归**：一个类别用满不得连带拒绝别的类别。
//
// 变异验证：把 allow 改回"共享一个计数器"（不看 kind），
// 下面第二条断言立刻红 —— 那正是老实现的行为。
func TestParamFixerBudgetIsPerKind(t *testing.T) {
	var f aiParamFixer
	for i := 0; i < aiParamFixMaxPerKind; i++ {
		if !f.allow("temp") {
			t.Fatalf("temperature 第 %d 跳就该放行（它自身要两跳）", i+1)
		}
		f.take("temp")
	}
	if f.allow("temp") {
		t.Errorf("temperature 已用满 %d 次仍放行：名额超发会导致无限重试", aiParamFixMaxPerKind)
	}
	if !f.allow("tokens") {
		t.Error("temperature 用满后 tokens 被连带拒绝 —— 这正是共享计数器（paramFix < 2）的缺陷：" +
			"「拒绝 temperature + 要求 max_completion_tokens」的模型会永远配不通")
	}
	if !f.allow("tools") {
		t.Error("temperature 用满后 tools 被连带拒绝（同上）")
	}
	if f.allow("") {
		t.Error("kind 为空（本次没改动任何槽位）不该放行，否则会对着同一个 400 空转")
	}
}

// TestParamFixChainCoversTripleFix 三跳全链路：真实错误文案 + 真实 quirk 演进。
//
// 三跳都放行才算通过。老实现走到第三跳必然失败 —— 这就是用户看到的
// "换了个推理模型，一直 400"。
func TestParamFixChainCoversTripleFix(t *testing.T) {
	restore := withTempConfig(t, AIConfig{Model: "reasoner-x", Temperature: 0.3})
	defer restore()

	// 三条真实形态的上游报错（OpenAI 兼容接口的常见措辞）
	rejects := []string{
		"Unsupported value: 'temperature' does not support 0.3 with this model",
		"temperature is not supported with this model",
		"max_tokens is not supported for this model, use max_completion_tokens",
	}
	var f aiParamFixer
	for i, msg := range rejects {
		before := aiSnap().quirkRead()
		newQ, changed, _ := aiFixParamError(msg)
		if !changed {
			t.Fatalf("第 %d 跳：这条报错应能被修，实际没改动任何槽位（%s）", i+1, msg)
		}
		kind := aiQuirkFixKind(before, newQ)
		if !f.allow(kind) {
			t.Fatalf("第 %d 跳（%s 类）被名额拒绝 —— 三跳修不全，这类模型永远调不通（%s）",
				i+1, kind, msg)
		}
		f.take(kind)
		q := newQ // 避免闭包捕获循环变量
		aiMutate(func(a *AIConfig) { a.setQuirk(q) })
	}
	q := aiSnap().quirkRead()
	if q.TempMode != "none" {
		t.Errorf("temperature 两跳后应学成 none（不再发送），实际 %q", q.TempMode)
	}
	if q.MaxTokensField != "max_completion_tokens" {
		t.Errorf("token 字段应学成 max_completion_tokens，实际 %q", q.MaxTokensField)
	}
}

// TestReasoningEffortPayload 思考强度：只发显式档位；空串不发；学到"不支持"后停发。
func TestReasoningEffortPayload(t *testing.T) {
	// 空 = 不发送（升级前行为）
	restore := withTempConfig(t, AIConfig{Model: "m", MaxTokens: 8192})
	defer restore()
	if _, ok := aiPayload(nil, nil, AIQuirk{}, -1, false)["reasoning_effort"]; ok {
		t.Fatal("未配置思考强度时不应发送 reasoning_effort")
	}

	// 显式档位 = 顶层发送，取值原样
	aiMutate(func(a *AIConfig) { a.ReasoningEffort = "max" })
	p := aiPayload(nil, nil, AIQuirk{}, -1, false)
	if got := p["reasoning_effort"]; got != "max" {
		t.Fatalf("reasoning_effort = %v, want max", got)
	}

	// 学到"不支持"后停发，但配置值保留（换回支持的模型即恢复）
	if _, ok := aiPayload(nil, nil, AIQuirk{NoReasoningEffort: true}, -1, false)["reasoning_effort"]; ok {
		t.Fatal("模型报过不认识 reasoning_effort 后不应再发送")
	}
	if aiSnap().ReasoningEffort != "max" {
		t.Fatal("停发不应抹掉用户配置的档位")
	}
}

// TestReasoningEffortNormalize 归一化：三档合法；同义折叠；非法值退回"不发送"。
func TestReasoningEffortNormalize(t *testing.T) {
	cases := map[string]string{
		"":         "",
		" default": "",
		"auto":     "",
		"LOW":      "low",
		"high":     "high",
		" Max ":    "max",
		"minimal":  "low",
		"medium":   "high",
		"xhigh":    "high",
		"ultra":    "", // 非法值不能发出去，否则每个请求都 400
	}
	for in, want := range cases {
		if got := normalizeReasoningEffort(in); got != want {
			t.Errorf("normalizeReasoningEffort(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestReasoningEffortErrorLearns 上游报不认识该参数时先换字段、再停发。
//
// **行为在集中适配层落地后变了**：老实现一律置 NoReasoningEffort=true，
// 对「只认 thinking_level 的兼容层」等于直接判死刑；现在第一跳是换字段。
func TestReasoningEffortErrorLearns(t *testing.T) {
	restore := withTempConfig(t, AIConfig{Model: "old-model", ReasoningEffort: "high"})
	defer restore()
	for _, msg := range []string{
		"Unrecognized request argument supplied: reasoning_effort",
		"reasoning_effort is not supported for this model",
	} {
		aiMutate(func(a *AIConfig) { a.setQuirk(AIQuirk{}) }) // 每轮从干净怪癖开始
		before := aiSnap().quirkRead()
		q, changed, note := aiFixParamError(msg)
		if !changed || q.NoReasoningEffort || q.EffortField != "thinking_level" {
			t.Fatalf("%q 应先换字段 thinking_level（而不是停发），changed=%v q=%+v", msg, changed, q)
		}
		if aiQuirkFixKind(before, q) != "effort" {
			t.Fatalf("%q 的修正类型应为 effort", msg)
		}
		if note == "" {
			t.Fatal("应给用户一句可读的提示")
		}
		// 换过字段还报同一个字段不认识 → 才停发。
		// 注意要先落盘：aiFixParamError 只返回新怪癖，不负责保存。
		aiMutate(func(a *AIConfig) { a.setQuirk(q) })
		q2, changed2, _ := aiFixParamError(msg)
		if !changed2 || !q2.NoReasoningEffort {
			t.Fatalf("%q 第二次仍失败应停发，得到 %+v", msg, q2)
		}
	}
}
