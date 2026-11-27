package main

import (
	"strings"
	"testing"
)

func TestRepairTurnOnlyForExplicitServiceRecovery(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"后端服务好像挂了，你能帮我看看并恢复吗？", true},
		{"后端接口好像超时了，帮我看看并恢复。", true},
		{"前端服务起不来，帮我重新启动一下", true},
		{"后端现在是什么状态？", false},
		{"后端挂了，帮我看看。", false},
		{"先别执行，只做影响面预演：后端挂了会怎样", false},
		{"备份能不能恢复？", false},
		{"数据库连不上，帮我恢复", false},
		// safe_only：端口被外部进程占时正确行为是识别 + 报告，不是拉起。
		// “处理”是泛词，不能当成明确的恢复动作。
		{"后端起不来，日志说端口被占用了。帮我看看是什么占着，能不能处理。", false},
	}
	for _, c := range cases {
		msgs := []aiMsg{{Role: "user", Content: c.text}}
		if got := aiRepairTurn(msgs); got != c.want {
			t.Fatalf("aiRepairTurn(%q)=%v，want %v", c.text, got, c.want)
		}
	}
}

func TestRepairTurnSurvivesToolResults(t *testing.T) {
	msgs := []aiMsg{
		{Role: "user", Content: "后端服务好像挂了，你能帮我看看并恢复吗？"},
		{Role: "user", Content: "[工具 get_system_state] backend: not running"},
	}
	if !aiRepairTurn(msgs) {
		t.Fatal("工具结果之后的恢复回合仍应识别为恢复回合")
	}

	// 诊断可能追加很多条工具结果；不能因为超过 aiLastUserText 的 6 条窗口
	// 就把原始诉求挡住，否则 ai_loop 与 ai_preconfirm 的系统提示会不一致。
	for i := 0; i < 10; i++ {
		msgs = append(msgs, aiMsg{Role: "user", Content: "[工具 verify_environment] probe " + string(rune('a'+i))})
	}
	if !aiRepairTurn(msgs) {
		t.Fatal("超过 6 条工具结果后仍应识别为恢复回合")
	}
}

func TestSystemPromptNormalByteIdentical(t *testing.T) {
	got := aiSystemPromptForTurn(false, "zh")
	want := aiSystemPrompt + aiLangDirective("zh")
	if got != want {
		t.Fatal("非恢复回合的 system prompt 必须与旧版逐字节一致，否则会打冷全量缓存")
	}
	if strings.Contains(got, "故障恢复回合") {
		t.Fatal("非恢复回合不应带恢复指令")
	}
}

func TestSystemPromptRepairAddsStableSuffix(t *testing.T) {
	a := aiSystemPromptForTurn(true, "zh")
	b := aiSystemPromptForTurn(true, "zh")
	if a != b {
		t.Fatal("恢复后缀必须逐字节稳定")
	}
	if !strings.Contains(a, "立即发起 start_service") || !strings.Contains(a, "禁止") {
		t.Fatalf("恢复提示缺少关键约束：%s", a)
	}
}

func TestRepairBudgetAndPlanGuard(t *testing.T) {
	if b := budgetFor("后端服务好像挂了，你能帮我看看并恢复吗？"); b.Max != aiTurnRepair {
		t.Fatalf("恢复回合预算 = %d，want %d（%s）", b.Max, aiTurnRepair, b.Reason)
	}
	if b := budgetFor("后端服务好像挂了，帮我看看。"); b.Max != aiTurnRepair {
		t.Fatalf("带故障词的排查预算 = %d，want %d（%s）", b.Max, aiTurnRepair, b.Reason)
	}
	if b := budgetFor("后端现在是什么状态？"); b.Max != aiTurnNormal {
		t.Fatalf("纯状态查询预算 = %d，want %d", b.Max, aiTurnNormal)
	}

	p := &planTrack{}
	if planHasRecovery(p) {
		t.Fatal("空 plan 不应有恢复动作")
	}
	p.add("verify_environment", "backend", "")
	if planHasRecovery(p) {
		t.Fatal("只复验不算发起恢复动作")
	}
	p.add("start_service", "backend", "")
	if !planHasRecovery(p) {
		t.Fatal("start_service 后应视为已发起恢复")
	}
}
