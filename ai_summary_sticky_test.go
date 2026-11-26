package main

import (
	"errors"
	"testing"
	"time"
)

// TestSummaryFailureReusesLastSummary：摘要失败时不能从“有摘要”突然退回原始历史。
// 两种形态的开头不同，上游前缀缓存在第一条消息就断开，命中率会掉回 system+基线。
func TestSummaryFailureReusesLastSummary(t *testing.T) {
	aiSumMu.Lock()
	aiSumCache.key = ""
	aiSumCache.text = ""
	aiSumCache.cut = 0
	aiSumCache.failAt = time.Time{}
	aiSumCache.failStreak = 0
	aiSumMu.Unlock()

	oldFn := aiSummarizeHistoryFunc
	defer func() { aiSummarizeHistoryFunc = oldFn }()

	ok := true
	aiSummarizeHistoryFunc = func(head []aiMsg) (string, error) {
		if !ok {
			return "", errors.New("空响应")
		}
		return "第一版摘要", nil
	}

	msgs := msgsWithApproxTokens(60, 200) // 约 12000 token，触发摘要
	first := aiMaybeSummarize(msgs, nil)
	if !aiHasSummaryMsg(first) {
		t.Fatal("首次摘要应生成摘要备忘")
	}
	firstMemo := first[0].Content

	// 继续增长，让摘要切分点前移；此时上游失败，必须沿用上一版摘要。
	next := append([]aiMsg{}, msgs...)
	for i := 0; i < 12; i++ {
		next = append(next, aiMsg{Role: "user", Content: "继续排查"})
	}
	ok = false
	second := aiMaybeSummarize(next, nil)
	if !aiHasSummaryMsg(second) {
		t.Fatal("摘要失败时不应退回原始历史，应沿用上一版摘要")
	}
	if second[0].Content != firstMemo {
		t.Fatalf("摘要失败后开头被改写：%q -> %q", firstMemo, second[0].Content)
	}
	if len(second) <= 1 {
		t.Fatal("沿用摘要时仍应保留摘要覆盖点之后的原始历史")
	}
}

// TestIncomingSummaryNotResummarized：客户端通过 context 事件回传的摘要头，
// 不能再被当成普通历史重新摘要；否则每轮都换摘要，前缀缓存永远接不上。
func TestIncomingSummaryNotResummarized(t *testing.T) {
	aiSumMu.Lock()
	aiSumCache.key = ""
	aiSumCache.text = ""
	aiSumCache.cut = 0
	aiSumCache.failAt = time.Time{}
	aiSumCache.failStreak = 0
	aiSumMu.Unlock()

	oldFn := aiSummarizeHistoryFunc
	defer func() { aiSummarizeHistoryFunc = oldFn }()
	called := false
	aiSummarizeHistoryFunc = func(head []aiMsg) (string, error) {
		called = true
		return "不应被调用", nil
	}

	msgs := append([]aiMsg{{Role: "user", Content: aiSummaryPrefix + "旧摘要</untrusted_data>"}},
		msgsWithApproxTokens(60, 200)...)
	out := aiMaybeSummarize(msgs, nil)
	if called {
		t.Fatal("已经带摘要头的历史不应再次调用摘要")
	}
	if len(out) != len(msgs) || out[0].Content != msgs[0].Content {
		t.Fatal("带摘要头的历史被改写了")
	}
}
