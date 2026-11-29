package main

// ai_body_test.go —— 请求体是否完整到达（对应线上那条
// 「请求体未到达（被本机代理/预览容器拦截）」的告警）。
//
// 这条告警一旦误判，服务端会用回退头里的**最后一句**重建上下文：
// 历史全丢、模型当场失忆、这一轮缓存也全部作废。所以必须有个用例把
// 「正常请求体不会被误判成丢失」钉住。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestChatBodyReachesLoopIntact(t *testing.T) {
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

	body := `{"messages":[{"role":"user","content":"第一句"},{"role":"assistant","content":"第二句"},{"role":"user","content":"现在服务正常吗"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handleAIChat(rec, req)

	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 {
		t.Fatal("上游一次都没被调用")
	}
	ms := got[0]
	// 循环把 system 放在最前、基线紧随其后，并把环境快照插在**真实提问之前**
	// （不能垫最后，否则模型最后看到的是一条“这不是用户发言”的机器数据）。
	if len(ms) < 6 {
		t.Fatalf("请求体被吞了：上游只收到 %d 条消息", len(ms))
	}
	if ms[0].Role != "system" {
		t.Fatalf("第 1 条应当是 system，实际 %q", ms[0].Role)
	}
	if !strings.HasPrefix(ms[1].Content, "（系统注入的项目与组件基线") {
		t.Fatalf("第 2 条应当是固定基线，实际 %q", ms[1].Content)
	}
	if ms[2].Content != "第一句" || ms[3].Content != "第二句" {
		t.Fatalf("历史对话被改动：%q / %q", ms[2].Content, ms[3].Content)
	}
	snapIdx := -1
	for i, m := range ms[:len(ms)-1] {
		if strings.HasPrefix(m.Content, "（系统注入的当前环境快照") {
			snapIdx = i
		}
	}
	if snapIdx < 0 {
		t.Fatalf("状态问句的快照应在真实提问之前，实际消息：%v", ms)
	}
	if ms[len(ms)-1].Content != "现在服务正常吗" {
		t.Fatalf("最后一条必须是真实提问，实际 %q", ms[len(ms)-1].Content)
	}
}

// TestGreetingSkipsVolatileSnapshot：普通问候不应该注入易变环境快照。
// 快照每回合都变，又会插在提问前；带着它，新回合的缓存前缀只能到
// system + 基线（线上表现为固定 hit=9216、命中率在 40% 和 95% 之间跳）。
func TestGreetingSkipsVolatileSnapshot(t *testing.T) {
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
		fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"delta":{"content":"你好"},"finish_reason":"stop"}]}`)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	oldAI := cfg.AI
	cfg.AI = &AIConfig{Enabled: true, Provider: "test", BaseURL: upstream.URL, APIKey: "k", Model: "test-model"}
	defer func() { cfg.AI = oldAI }()

	body := `{"messages":[{"role":"user","content":"你好"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handleAIChat(rec, req)

	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 {
		t.Fatal("上游一次都没被调用")
	}
	for _, m := range got[0] {
		if m.Role != "user" {
			continue
		}
		if strings.HasPrefix(m.Content, "（系统注入的当前环境快照") {
			t.Fatalf("普通问候不应注入易变快照，实际内容：%q", m.Content)
		}
	}
}

// TestBodyRecoveredFromHeader：body 丢失时用回退头里的 recent 恢复多轮上下文。
// 只恢复一句会让模型失忆、重新问一遍；恢复最近几条才能接着干活。
func TestBodyRecoveredFromHeader(t *testing.T) {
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

	// 请求体为空，但回退头里带 4 条最近消息
	fb := `{"last":"第三句","recent":[{"r":"user","c":"第一句"},{"r":"assistant","c":"第二句"},{"r":"user","c":"第三句"}],"lang":"zh"}`
	req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-EnvKit-Chat-Fallback", url.QueryEscape(fb))
	rec := httptest.NewRecorder()
	handleAIChat(rec, req)

	if out := rec.Body.String(); !strings.Contains(out, `"type":"body_recovered"`) {
		t.Fatalf("应当把「已降级恢复」告诉界面，实际流内容：%s", firstLines(out, 300))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) == 0 {
		t.Fatal("上游一次都没被调用（说明空 body 直接把回合掐了）")
	}
	ms := got[0]
	if len(ms) < 5 {
		t.Fatalf("应当恢复 3 条历史（+system+基线），实际只有 %d 条", len(ms))
	}
	if !strings.HasPrefix(ms[1].Content, "（系统注入的项目与组件基线") ||
		ms[2].Content != "第一句" || ms[len(ms)-1].Content != "第三句" {
		t.Fatalf("恢复出来的上下文不对：%q / %q / %q", ms[1].Content, ms[2].Content, ms[len(ms)-1].Content)
	}
}
