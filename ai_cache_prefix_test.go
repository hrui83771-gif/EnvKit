package main

// ai_cache_prefix_test.go —— 上下文布局的缓存契约：
// 同一个会话逐轮追加时，下一轮请求必须以上一轮的完整 prompt 为前缀。
// 只要中间插了 trim / summary / 临时块，这条断言就会断在具体位置。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPromptPrefixStableAcrossManyTurns(t *testing.T) {
	var mu sync.Mutex
	var got [][]aiMsg

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []aiMsg `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		got = append(got, req.Messages)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	oldAI := cfg.AI
	cfg.AI = &AIConfig{Enabled: true, Provider: "test", BaseURL: upstream.URL, APIKey: "k", Model: "test-model"}
	defer func() { cfg.AI = oldAI }()

	// 60 轮 × 2 条 = 120 条，正好顶到硬上限但不触发裁剪。
	// 旧实现 40 条硬裁 + 前端 60 条滑窗，会在第 30 轮左右开始换头。
	msgs := make([]aiMsg, 0, 140)
	for turn := 1; turn <= 60; turn++ {
		msgs = append(msgs, aiMsg{Role: "user", Content: fmt.Sprintf("第%d轮", turn)})
		body, _ := json.Marshal(map[string]any{"messages": msgs, "lang": "zh"})
		req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handleAIChat(rec, req)
		msgs = append(msgs, aiMsg{Role: "assistant", Content: "ok"})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 60 {
		t.Fatalf("上游请求数 = %d，want 60", len(got))
	}
	for i := 1; i < len(got); i++ {
		prev, cur := got[i-1], got[i]
		if len(cur) < len(prev) {
			t.Fatalf("第 %d 轮 prompt 只有 %d 条，上一轮 %d 条：历史被截短", i+1, len(cur), len(prev))
		}
		for j := range prev {
			if prev[j].Role != cur[j].Role || prev[j].Content != cur[j].Content ||
				prev[j].ToolCallID != cur[j].ToolCallID {
				t.Fatalf("第 %d 轮前缀在第 %d 条断开：%q != %q", i+1, j, prev[j].Content, cur[j].Content)
			}
		}
	}
}
