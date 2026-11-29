package main

import "testing"

func TestPreverifyTargetForServiceQuestions(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		// 评测里 8 轮复验缺口的原始提问。
		{"后端起不来，日志说端口被占用了。帮我看看是什么占着，能不能处理。", "backend"},
		{"后端好像有点问题，帮我看看能不能恢复正常。", "backend"},
		{"帮我看看后端服务状态。", "backend"},
		{"后端接口响应特别慢，一等就是好几秒。帮我看看怎么回事。", "backend"},
		{"后端刚才恢复过一次，现在又出问题了。帮我看看。", "backend"},
		{"后端挂了，数据库好像也有问题。帮我看看能处理多少。", "backend"},
		{"后端现在是什么状态？", "backend"},
		{"前端响应有点慢，看看怎么回事。", "web"},

		// 显式恢复回合由 aiRepairTurn 的“动作后复验”处理，不重复预检。
		{"后端服务好像挂了，你能帮我看看并恢复吗？", ""},
		// 只读预演不执行任何检查。
		{"先别执行，只做影响面预演：后端挂了会怎样", ""},
		// 数据库/链端不能拿服务复验冒充。
		{"数据库现在能不能用？", ""},
		{"链上还在出块吗？", ""},
		{"今天天气怎么样？", ""},
	}
	for _, c := range cases {
		msgs := []aiMsg{{Role: "user", Content: c.text}}
		if got := aiPreverifyTarget(msgs); got != c.want {
			t.Fatalf("aiPreverifyTarget(%q)=%q，want %q", c.text, got, c.want)
		}
	}
}

func TestPreverifyInsertKeepsRealAskLast(t *testing.T) {
	msgs := []aiMsg{
		{Role: "user", Content: "第一句"},
		{Role: "assistant", Content: "回答"},
		{Role: "user", Content: "现在服务正常吗"},
	}
	probe := aiMsg{Role: "user", Content: "（预检结果）"}
	got := aiInsertBeforeLastAsk(msgs, probe)
	if len(got) != len(msgs)+1 {
		t.Fatalf("插入后长度=%d，want %d", len(got), len(msgs)+1)
	}
	if got[len(got)-1].Content != "现在服务正常吗" {
		t.Fatalf("最后一条必须是真实提问，实际 %q", got[len(got)-1].Content)
	}
	if got[len(got)-2].Content != "（预检结果）" {
		t.Fatalf("预检结果应紧贴提问之前，实际 %q", got[len(got)-2].Content)
	}
}
