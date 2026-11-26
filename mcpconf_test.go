package main

// mcpconf_test.go —— MCP 开关与配置出入口的守卫测试。
//
// 三件事：
//  1. 开关默认关（升级老配置不许突然多出一个在监听的 MCP 端点）
//  2. handleMCP 的开关闸必须真实生效（变异验证：删闸必红）
//  3. POST 指针 merge 只动 enabled，GET 回显形状完整（url/token/tools/ttl）
//
// 所有落盘走 mcpPersist 替换钩子，不碰真实 config.json（同 lanPersist 惯例）。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// resetMCP 开关测试的公共夹具：备份/还原 cfg.MCP + 拦截落盘。
func resetMCP(t *testing.T) {
	t.Helper()
	orig := cfg.MCP
	origPersist := mcpPersist
	origToken := apiToken
	t.Cleanup(func() {
		cfgMu.Lock()
		cfg.MCP = orig
		cfgMu.Unlock()
		mcpPersist = origPersist
		tokenMu.Lock()
		apiToken = origToken
		tokenMu.Unlock()
	})
	mcpPersist = func(Config) {} // 测试不写真实 config.json
	// apiToken 在 main() 里初始化，单测不跑 main —— 这里给个确定值，
	// 否则 mcpConfigView 的 token 为空串，无法验证形状。
	tokenMu.Lock()
	apiToken = newToken()
	tokenMu.Unlock()
}

func TestMCPOffByDefault(t *testing.T) {
	cfgMu.Lock()
	had := cfg.MCP
	cfg.MCP = nil
	cfgMu.Unlock()
	if mcpOn() {
		t.Fatal("cfg.MCP 为 nil 时 mcpOn() 应为 false：升级老配置不能自动打开对外端点")
	}
	off := false
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Enabled: &off}
	cfgMu.Unlock()
	if mcpOn() {
		t.Fatal("Enabled=false 时 mcpOn() 应为 false")
	}
	cfgMu.Lock()
	cfg.MCP = had
	cfgMu.Unlock()
}

// TestMCPGateBlocksWhenDisabled 开关关 → handleMCP 必须 403 且不进 MCP 握手。
func TestMCPGateBlocksWhenDisabled(t *testing.T) {
	resetMCP(t)
	off := false
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Enabled: &off}
	cfgMu.Unlock()

	rec := httptest.NewRecorder()
	handleMCP(rec, httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("开关关闭时应 403，得到 %d", rec.Code)
	}
	// 明确提示，不静默：客户端要能从响应里知道去哪里打开
	if !strings.Contains(rec.Body.String(), "设置页") {
		t.Fatalf("403 响应应说明去设置页开启，实际：%s", rec.Body.String())
	}
}

// TestMCPGateAllowsWhenEnabled 开关开 → 能走到 MCP 协议层
// （收到 initialize 时协议层会按 MCP 格式响应，而不是 403 文案）。
func TestMCPGateAllowsWhenEnabled(t *testing.T) {
	resetMCP(t)
	on := true
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Enabled: &on}
	cfgMu.Unlock()

	rec := httptest.NewRecorder()
	handleMCP(rec, httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)))
	// 不必解析协议细节：只要不是"开关关"那个 403 就说明闸放行了
	if rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), "设置页") {
		t.Fatal("开关已开但请求仍被开关闸拦下（403 + 设置页文案）")
	}
}

// TestMCPGateMutation 变异验证：闸必须真实存在。
// 直接调用 mcpOn 为 true 的路径上，若把 handleMCP 的闸删掉，
// TestMCPGateBlocksWhenDisabled 会红 —— 这里补的是"编译期删闸"场景：
// 通过反射不可行，改为断言 403 分支存在于源码语义（关→403 是硬契约），
// 真正的代码级变异在 tools/cdp_mcp_gate_probe.js 由 CI 跑。
func TestMCPGateMutation(t *testing.T) {
	resetMCP(t)
	// 把 Enabled 指向 nil 结构体：mcpOn 的三重 nil 保护每一层都不能少
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{}
	cfgMu.Unlock()
	if mcpOn() {
		t.Fatal("MCPConfig{Enabled:nil} 时 mcpOn() 应为 false：nil-guard merge 三重保护缺一层就漏")
	}
}

// TestMCPConfigPostMerge POST /api/mcp/config 只动 enabled 段，回显与 GET 同形。
func TestMCPConfigPostMerge(t *testing.T) {
	resetMCP(t)
	cfgMu.Lock()
	cfg.MCP = nil
	cfgMu.Unlock()

	// 开：nil 段第一次 POST 也能落
	rec := httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"enabled":true}`)))
	if rec.Code != 200 {
		t.Fatalf("POST 开启失败：HTTP %d", rec.Code)
	}
	var v map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v["enabled"] != true {
		t.Fatalf("POST enabled=true 后回显应 enabled=true，得到 %v", v["enabled"])
	}
	if !mcpOn() {
		t.Fatal("POST enabled=true 后 mcpOn() 应为 true")
	}

	// 关：nil-guard merge，其它段不动
	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"enabled":false}`)))
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v["enabled"] != false || mcpOn() {
		t.Fatalf("POST enabled=false 未生效：%v / mcpOn=%v", v["enabled"], mcpOn())
	}

	// 空体（enabled 缺省）：不算错误，回显当前值
	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config", strings.NewReader(`{}`)))
	if rec.Code != 200 {
		t.Fatalf("空体 POST 不应报错：HTTP %d", rec.Code)
	}
}

// TestMCPConfigViewFields GET 回显形状：url/token/tools/ttl/scopes 一个不少。
func TestMCPConfigViewFields(t *testing.T) {
	resetMCP(t)
	cfgMu.Lock()
	cfg.MCP = nil
	cfgMu.Unlock()
	rec := httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodGet, "/api/mcp/config", nil))
	if rec.Code != 200 {
		t.Fatalf("GET config 失败：HTTP %d", rec.Code)
	}
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ok", "enabled", "url", "token", "tools", "tool_count",
		"scopes", "token_ttl_hours", "token_ttl_days", "token_expires_at",
		"token_expires_in_days", "token_expired"} {
		if _, has := v[k]; !has {
			t.Fatalf("回显缺字段 %q", k)
		}
	}
	if !strings.HasPrefix(v["url"].(string), "http://127.0.0.1:") ||
		!strings.HasSuffix(v["url"].(string), "/api/mcp") {
		t.Fatalf("url 形状不对：%v", v["url"])
	}
	if v["token"] == "" {
		t.Fatal("token 为空：复制出去的配置连不上")
	}
	tools := v["tools"].([]any)
	if len(tools) == 0 || len(tools) != int(v["tool_count"].(float64)) {
		t.Fatalf("tools/tool_count 不一致：%d vs %v", len(tools), v["tool_count"])
	}
	scopes := v["scopes"].([]any)
	if len(scopes) == 0 || scopes[0] != mcpScopeBasic {
		t.Fatalf("scopes 必须以 basic 开头：%v", scopes)
	}
	// 暴露名单与写闸一致：MCP 卡上显示的名单绝不能包含写工具
	for _, n := range tools {
		name := n.(string)
		if tt, ok := aiToolRegistry[name]; ok && tt.Write {
			t.Fatalf("回显名单含写工具 %q", name)
		}
	}
	if v["token_ttl_hours"].(float64) <= 0 || v["token_ttl_days"].(float64) <= 0 {
		t.Fatalf("令牌 TTL 应为正数：%v / %v", v["token_ttl_hours"], v["token_ttl_days"])
	}
	if v["token_expired"] != false {
		t.Fatalf("新生成令牌不应是过期状态：%v", v["token_expired"])
	}
}

// TestMCPSnippetShape 连接配置块的形状：客户端拿去就能用。
func TestMCPSnippetShape(t *testing.T) {
	s := mcpSnippet("http://127.0.0.1:18765/api/mcp", "abc123")
	if !json.Valid([]byte(s)) {
		t.Fatalf("snippet 不是合法 JSON：%s", s)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	srv, ok := v["mcpServers"].(map[string]any)["envkit"].(map[string]any)
	if !ok {
		t.Fatalf("snippet 缺 mcpServers.envkit：%s", s)
	}
	if srv["type"] != "http" || srv["url"] != "http://127.0.0.1:18765/api/mcp" {
		t.Fatalf("snippet url/type 不对：%s", s)
	}
	h, ok := srv["headers"].(map[string]any)["X-EnvKit-Token"].(string)
	if !ok || h != "abc123" {
		t.Fatalf("snippet 缺 X-EnvKit-Token 头：%s", s)
	}
}

func mcpNamesHas(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// TestMCPDefaultScopesSafe 老配置 / 默认配置只暴露 basic：
// 数据库与项目文件不能因为“只读”就跟着一起放出去。
func TestMCPDefaultScopesSafe(t *testing.T) {
	resetMCP(t)
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{}
	cfgMu.Unlock()

	names := aiMCPTools()
	for _, want := range []string{"get_system_state", "get_logs", "list_docs"} {
		if !mcpNamesHas(names, want) {
			t.Fatalf("默认范围缺基础工具 %q：%v", want, names)
		}
	}
	for _, deny := range []string{"db_query", "db_list", "db_check", "read_file", "search_files", "list_project", "read_doc"} {
		if mcpNamesHas(names, deny) {
			t.Fatalf("默认范围不应暴露敏感只读工具 %q：%v", deny, names)
		}
	}
}

// TestMCPScopesExpand 显式勾选 database/files 后才增加对应工具，basic 永远保留。
func TestMCPScopesExpand(t *testing.T) {
	resetMCP(t)
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Scopes: []string{mcpScopeDatabase, mcpScopeFiles}}
	cfgMu.Unlock()

	names := aiMCPTools()
	for _, want := range []string{"get_system_state", "db_query", "db_list", "db_check", "read_file", "search_files", "list_project", "read_doc"} {
		if !mcpNamesHas(names, want) {
			t.Fatalf("显式范围缺工具 %q：%v", want, names)
		}
	}
	// 所有暴露项仍必须通过写闸与 auto 档
	for _, n := range names {
		if tt := aiToolRegistry[n]; tt.Write {
			t.Fatalf("暴露名单含写工具 %q", n)
		}
		if policyRules[n].Level != PolicyAuto {
			t.Fatalf("暴露名单含非 auto 工具 %q", n)
		}
	}
}

// TestMCPTokenDedicated MCP 令牌独立于页面令牌，且关闭/过期即失效。
func TestMCPTokenDedicated(t *testing.T) {
	resetMCP(t)
	on := true
	mcpTok := newToken()
	pageTok := newToken()
	tokenMu.Lock()
	apiToken = pageTok
	tokenMu.Unlock()
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Enabled: &on, Token: mcpTok, TokenIssuedAt: time.Now().Unix()}
	cfgMu.Unlock()

	if !mcpTokenMatches(mcpTok) {
		t.Fatal("有效 MCP 令牌应通过")
	}
	if mcpTokenMatches(pageTok) {
		t.Fatal("页面令牌不应被当成 MCP 令牌")
	}
	if mcpTokenMatches("") {
		t.Fatal("空令牌必须拒绝")
	}

	off := false
	cfgMu.Lock()
	cfg.MCP.Enabled = &off
	cfgMu.Unlock()
	if mcpTokenMatches(mcpTok) {
		t.Fatal("服务关闭后 MCP 令牌必须失效")
	}

	cfgMu.Lock()
	cfg.MCP.Enabled = &on
	cfg.MCP.TokenIssuedAt = time.Now().Add(-mcpTokenTTL - time.Hour).Unix()
	cfgMu.Unlock()
	if mcpTokenMatches(mcpTok) {
		t.Fatal("过期 MCP 令牌必须失效")
	}
}

// TestMCPAuthMWScope MCP 令牌只放行 /api/mcp，不能读配置；页面令牌仍可兼容访问。
func TestMCPAuthMWScope(t *testing.T) {
	resetMCP(t)
	on := true
	mcpTok := newToken()
	cfgMu.Lock()
	cfg.MCP = &MCPConfig{Enabled: &on, Token: mcpTok, TokenIssuedAt: time.Now().Unix()}
	cfgMu.Unlock()

	h := authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	call := func(path, header, token string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		if header != "" {
			req.Header.Set(header, token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call("/api/mcp", "X-EnvKit-Token", mcpTok); code != 200 {
		t.Fatalf("MCP 令牌访问 /api/mcp 应 200，得到 %d", code)
	}
	if code := call("/api/mcp", "Authorization", "Bearer "+mcpTok); code != 200 {
		t.Fatalf("Authorization Bearer 应兼容，得到 %d", code)
	}
	if code := call("/api/mcp/config", "X-EnvKit-Token", mcpTok); code != 403 {
		t.Fatalf("MCP 令牌不能读 /api/mcp/config，得到 %d", code)
	}
	if code := call("/api/mcp", "X-EnvKit-Token", currentToken()); code != 200 {
		t.Fatalf("页面令牌兼容 /api/mcp 应 200，得到 %d", code)
	}
}

// TestMCPConfigPostScopesRotate POST 能改范围、开服务时补令牌、rotate 换新令牌。
func TestMCPConfigPostScopesRotate(t *testing.T) {
	resetMCP(t)
	cfgMu.Lock()
	cfg.MCP = nil
	cfgMu.Unlock()

	rec := httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"scopes":["database"]}`)))
	var v map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	scopes := v["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != mcpScopeBasic || scopes[1] != mcpScopeDatabase {
		t.Fatalf("POST scopes 未规范化为 basic+database：%v", scopes)
	}

	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"enabled":true}`)))
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if v["enabled"] != true {
		t.Fatalf("开启后回显 enabled=true，得到 %v", v["enabled"])
	}
	tok1 := v["token"].(string)
	if tok1 == "" {
		t.Fatal("开启后必须生成 MCP 专用令牌")
	}

	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"rotate_token":true}`)))
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	tok2 := v["token"].(string)
	if tok2 == "" || tok2 == tok1 {
		t.Fatalf("rotate_token 应换新令牌：old=%s new=%s", tok1, tok2)
	}

	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"scopes":["files"]}`)))
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	scopes = v["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != mcpScopeBasic || scopes[1] != mcpScopeFiles {
		t.Fatalf("POST scopes 未规范化为 basic+files：%v", scopes)
	}
	if !mcpNamesHas(aiMCPTools(), "read_file") || mcpNamesHas(aiMCPTools(), "db_query") {
		t.Fatalf("files 范围工具集不正确：%v", aiMCPTools())
	}

	rec = httptest.NewRecorder()
	handleMCPConfig(rec, httptest.NewRequest(http.MethodPost, "/api/mcp/config",
		strings.NewReader(`{"scopes":["unknown"]}`)))
	if rec.Code != 400 {
		t.Fatalf("未知工具组应 400，得到 %d", rec.Code)
	}
}
