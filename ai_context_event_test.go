package main

// ai_context_event_test.go —— 服务端把“本轮实际用过的消息”回传给客户端。
//
// 没有这条事件，客户端下一轮只有 user + 最终 assistant，上一轮 prompt 里的
// assistant(tool_calls) + tool 结果全丢，前缀在第一次工具调用处断开。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const cacheProbeTool = "cache_probe_tool"

// context 不能走 aiMsg.MarshalJSON，否则 images/docs 会被清掉。
// 带附件的那一轮，下一轮重新挂载要靠这些引用；前缀要逐字节对得上。
func TestContextMessagesPreserveAttachments(t *testing.T) {
	msgs := []aiMsg{{
		Role:    "user",
		Content: "看这张图和这份报告",
		Images:  []aiImage{{ID: strings.Repeat("a", 32), Name: "error.png"}},
		Docs:    []aiDocRef{{ID: strings.Repeat("b", 32), Name: "report.pdf", Kind: "pdf", Chars: 12}},
	}}
	raw, err := json.Marshal(aiContextMessages(msgs))
	if err != nil {
		t.Fatalf("context 序列化失败：%v", err)
	}
	var got []map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("context 反序列化失败：%v", err)
	}
	if len(got) != 1 {
		t.Fatalf("messages 条数 = %d，want 1", len(got))
	}
	if _, ok := got[0]["images"]; !ok {
		t.Fatalf("context 丢了 images：%s", raw)
	}
	if _, ok := got[0]["docs"]; !ok {
		t.Fatalf("context 丢了 docs：%s", raw)
	}
}

func TestContextEventCarriesToolTrace(t *testing.T) {
	var mu sync.Mutex
	var captured [][]aiMsg

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []aiMsg `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		captured = append(captured, req.Messages)
		n := len(captured)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprintf(w, "data: %s\n\n",
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_cache_1","type":"function","function":{"name":"`+cacheProbeTool+`","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`)
		} else {
			fmt.Fprintf(w, "data: %s\n\n",
				`{"choices":[{"delta":{"content":"工具查完了。"},"finish_reason":"stop"}]}`)
		}
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}))
	defer upstream.Close()

	aiToolRegistry[cacheProbeTool] = aiTool{
		Desc:   "缓存测试用只读工具",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}},
		Execute: func(map[string]any) (string, error) {
			return "工具结果：一切正常", nil
		},
	}
	defer delete(aiToolRegistry, cacheProbeTool)

	oldAI := cfg.AI
	cfg.AI = &AIConfig{Enabled: true, Provider: "test", BaseURL: upstream.URL, APIKey: "k", Model: "test-model"}
	defer func() { cfg.AI = oldAI }()

	rec := httptest.NewRecorder()
	aiRunLoop(context.Background(), rec, rec, []aiMsg{{Role: "user", Content: "查一下"}}, false, true, "zh")
	body := rec.Body.String()
	var ctxMsgs []aiMsg
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev map[string]json.RawMessage
		if json.Unmarshal([]byte(line[6:]), &ev) != nil {
			continue
		}
		if string(ev["type"]) != `"context"` {
			continue
		}
		if err := json.Unmarshal(ev["messages"], &ctxMsgs); err != nil {
			t.Fatalf("context.messages 解析失败：%v", err)
		}
	}
	if len(ctxMsgs) == 0 {
		t.Fatalf("没有收到 context 事件；SSE=%s", body)
	}
	hasCall, hasTool := false, false
	for _, m := range ctxMsgs {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			hasCall = true
		}
		if m.Role == "tool" && m.ToolCallID == "call_cache_1" {
			hasTool = true
		}
	}
	if !hasCall || !hasTool {
		t.Fatalf("context 丢了工具轨迹：hasCall=%v hasTool=%v msgs=%+v", hasCall, hasTool, ctxMsgs)
	}

	// 模拟客户端下一轮：把 context 原样当历史，追加一条新用户消息。
	second := append(append([]aiMsg{}, ctxMsgs...), aiMsg{Role: "user", Content: "下一轮"})
	rec2 := httptest.NewRecorder()
	aiRunLoop(context.Background(), rec2, rec2, second, false, true, "zh")

	mu.Lock()
	defer mu.Unlock()
	if len(captured) < 3 {
		t.Fatalf("上游请求数 = %d，want 至少 3", len(captured))
	}
	// captured[1] 是带工具结果的那次完整 prompt；下一轮必须完整包含它。
	for i := range captured[1] {
		if i >= len(captured[2]) || captured[1][i].Role != captured[2][i].Role ||
			captured[1][i].Content != captured[2][i].Content {
			t.Fatalf("工具轨迹后前缀在第 %d 条断开：%q != %q",
				i, captured[1][i].Content, captured[2][i].Content)
		}
	}
}
