package main

// ai_record_req.go —— 请求侧录像旁路（3.11 缓存攻坚）。
//
// ENVKIT_AI_RECORD_REQ=<文件路径>：把每次上游请求的**请求体原样**落盘（JSONL）。
// 与 ENVKIT_AI_RECORD 同一纪律：默认关闭、环境变量控制、不进用户配置。
//
// ## 为什么要记请求体
//
// 缓存命中率由「相邻两次请求的最长公共前缀」决定。aiReqFacts 只取结构特征
// （消息数/工具数），命中率掉点时看不见**哪个字节**打断了前缀。
// 缓存治理必须能 diff 请求——这个旁路就是为此存在：配合响应录像
// （ENVKIT_AI_RECORD）可以完整重建「发了什么、回了什么」。
// tools/cache_prefix_diff.py 读这份落盘做前缀对比。
//
// 隐私注意：请求体含环境快照与对话历史。与响应录像一样，这是 dev/debug
// 专用能力，输出应放 gitignore 的临时区，不要提交。

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// aiReqExchange 一次上游请求的录像条目（一行 JSONL）。
// Body 存原始请求体文本（含 messages/tools 全文），diff 工具按字节比前缀。
type aiReqExchange struct {
	V      int    `json:"v"`
	Seq    int    `json:"seq"`
	At     string `json:"at,omitempty"`
	Model  string `json:"model,omitempty"`
	Stream bool   `json:"stream,omitempty"`
	NMsgs  int    `json:"n_msgs,omitempty"`
	NTools int    `json:"n_tools,omitempty"`
	Body   string `json:"body"`
	Trunc  bool   `json:"trunc,omitempty"`
}

const aiReqRecordMaxBody = 8 << 20 // 8 MiB：请求体含全量历史，比响应上限宽一倍

var (
	aiReqRecMu   sync.Mutex
	aiReqRecSeq  int
	aiReqRecPath string
	aiReqRecInit bool
)

// aiRecordReq 在请求发出前抄一份请求体。依赖 req.GetBody（调用点用
// strings.NewReader 构造，非 nil），读的是副本，不消费真实 body。
// 没设环境变量时只有一次 getenv，生产路径行为不变。
func aiRecordReq(req *http.Request) {
	path := strings.TrimSpace(os.Getenv("ENVKIT_AI_RECORD_REQ"))
	if path == "" || req == nil || req.GetBody == nil {
		return
	}
	rc, err := req.GetBody()
	if err != nil || rc == nil {
		return
	}
	b, err := io.ReadAll(io.LimitReader(rc, aiReqRecordMaxBody+1))
	rc.Close()
	if err != nil {
		return
	}
	e := aiReqExchange{V: 1, At: nowStamp(), Body: string(b)}
	if len(b) > aiReqRecordMaxBody {
		e.Trunc = true
		e.Body = string(b[:aiReqRecordMaxBody])
	}
	var p struct {
		Model    string            `json:"model"`
		Stream   bool              `json:"stream"`
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	if json.Unmarshal(b, &p) == nil {
		e.Model, e.Stream = p.Model, p.Stream
		e.NMsgs, e.NTools = len(p.Messages), len(p.Tools)
	}
	aiReqRecMu.Lock()
	defer aiReqRecMu.Unlock()
	if !aiReqRecInit || aiReqRecPath != path {
		aiReqRecPath, aiReqRecInit, aiReqRecSeq = path, true, 0
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	aiReqRecSeq++
	e.Seq = aiReqRecSeq
	out, err := json.Marshal(e)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		warn(scSys, "AI", "请求录像文件无法写入（%v）", err)
		return
	}
	defer f.Close()
	_, _ = f.Write(append(out, '\n'))
}
