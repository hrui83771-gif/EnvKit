package main

// ai_effort_wire_test.go —— 思考强度必须真的出现在上游请求体里。
//
// 单测只验 aiPayload 是不够的：payload 造对了、但调用点用了别处构造的 body，
// 用户看到的仍然是"设了没效果"。这里用 httptest 当上游，走完整 /api/ai/chat，
// 直接读服务端收到的原始 JSON——这是"发没发"的唯一证据。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestReasoningEffortReachesUpstream(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	oldAI := cfg.AI
	cfg.AI = &AIConfig{Enabled: true, Provider: "test", BaseURL: upstream.URL,
		APIKey: "k", Model: "test-model", MaxTokens: 8192, ReasoningEffort: "max"}
	defer func() { cfg.AI = oldAI }()

	send := func() {
		body, _ := json.Marshal(map[string]any{
			"messages": []aiMsg{{Role: "user", Content: "你好"}},
			"lang":     "zh",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handleAIChat(rec, req)
	}

	// ① 配置了 max → 上游请求体必须带 reasoning_effort=max
	send()
	mu.Lock()
	if len(bodies) != 1 {
		mu.Unlock()
		t.Fatalf("上游请求数 = %d, want 1", len(bodies))
	}
	if got := bodies[0]["reasoning_effort"]; got != "max" {
		mu.Unlock()
		t.Fatalf("上游请求体 reasoning_effort = %v, want max（body=%v）", got, bodies[0])
	}
	mu.Unlock()

	// ② 该模型学到"不认识"之后：配置保留，但请求体里不能再出现
	aiMutate(func(a *AIConfig) { a.setQuirk(AIQuirk{NoReasoningEffort: true}) })
	send()
	mu.Lock()
	last := bodies[len(bodies)-1]
	mu.Unlock()
	if _, ok := last["reasoning_effort"]; ok {
		t.Fatalf("学到不支持后仍发送了 reasoning_effort：%v", last)
	}
	if aiSnap().ReasoningEffort != "max" {
		t.Fatal("停发不应抹掉用户配置的档位（换回支持的模型要能自动恢复）")
	}
}
