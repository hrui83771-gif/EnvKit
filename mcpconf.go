package main

// mcpconf.go —— MCP 服务开关与连接配置的出入口 /api/mcp/config（v3.8）。
//
// 与 handleLanConfig / handleDevConfig 同一范式：GET 回显生效值、
// POST 按指针字段增量提交（nil-guard merge 是唯一写入口）。
//
// ## 为什么开关放这里而不是 /api/config
//
// 同 Pet/Lan/Dev 的理由：老页面 configBody() 不回传 mcp 段，
// 整包保存会在任何一次自动保存里把它抹成零值。独立出入口 + mergeFormConfig
// 指针保护，两边只在"谁写谁的段"这一层耦合。
//
// ## 为什么 GET 里带令牌
//
// 「复制连接配置」按钮需要一份**此刻**能用的配置（URL + 令牌），粘贴到
// Claude Desktop / Cursor 就能连。令牌是 MCP 专用（90 天，独立于页面令牌），
// 所以配置块必须每次实时生成，且如实标注有效期。这个接口本身就在页面令牌
// 闸后面（authMW），拿到页面令牌的人才能读到 MCP 令牌，没有扩大暴露面。
//
// 过期不自动续：自动轮换会让正在用的客户端悄悄 401，用户只看到"连不上"。
// 设置页显示"剩余 N 天/已过期"，由用户点「重新生成令牌」显式完成。

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

// MCP 专用令牌的有效期。与页面令牌（12 小时）解耦：MCP 客户端通常长期挂着，
// 每天重新复制一次配置不是可接受的交互；90 天足够长，又比"永不过期"可控。
const mcpTokenTTL = 90 * 24 * time.Hour

func handleMCPConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// 老配置升级：enabled 已是 true 但没有 token 时，第一次打开设置页就补一个。
		// 只补空 token；已过期的不自动换，避免用户不知情地把正在用的客户端踢下线。
		if mcpEnsureToken() {
			mcpPersist(cfgSnapshot())
		}
		writeJSON(w, mcpConfigView())
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}

	var body struct {
		Enabled     *bool     `json:"enabled"`
		Scopes      *[]string `json:"scopes"`
		RotateToken bool      `json:"rotate_token"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		http.Error(w, "参数错误", 400)
		return
	}
	if body.Scopes != nil && !mcpScopeInputValid(*body.Scopes) {
		http.Error(w, "未知的 MCP 工具组", 400)
		return
	}
	if body.Enabled == nil && body.Scopes == nil && !body.RotateToken {
		writeJSON(w, mcpConfigView())
		return
	}

	var changed bool
	var notes []string
	saved := cfgUpdate(func(c *Config) {
		if c.MCP == nil {
			c.MCP = &MCPConfig{}
		}
		beforeOn := c.MCP.Enabled != nil && *c.MCP.Enabled
		beforeScopes := mcpNormalizeScopes(c.MCP.Scopes)

		if body.Enabled != nil {
			v := *body.Enabled
			c.MCP.Enabled = &v
			if beforeOn != v {
				changed = true
				if v {
					notes = append(notes, "MCP 服务开启")
				} else {
					notes = append(notes, "MCP 服务关闭")
				}
			}
			if v {
				if mcpEnsureTokenLocked(c) {
					changed = true
					notes = append(notes, "已生成 MCP 专用令牌")
				} else if mcpTokenExpiredLocked(c.MCP) {
					mcpRotateTokenLocked(c)
					changed = true
					notes = append(notes, "MCP 令牌已过期，已重新生成")
				}
			}
		}
		if body.Scopes != nil {
			ns := mcpNormalizeScopes(*body.Scopes)
			if !mcpScopesEqual(beforeScopes, ns) {
				c.MCP.Scopes = ns
				changed = true
				notes = append(notes, "MCP 工具范围="+strings.Join(ns, ","))
			}
		}
		if body.RotateToken {
			mcpRotateTokenLocked(c)
			changed = true
			notes = append(notes, "MCP 令牌已重新生成")
		}
	})
	if changed {
		mcpPersist(saved)
		msg := strings.Join(notes, "；")
		auditNow(actUser, "mcp_config", "config.json", "mcp", resOK, msg)
		info(scSys, "MCP", "%s", msg)
	}
	// 回显与 GET 同一份，页面不用自己拼
	writeJSON(w, mcpConfigView())
}

func mcpScopeInputValid(in []string) bool {
	for _, s := range in {
		switch s {
		case mcpScopeBasic, mcpScopeDatabase, mcpScopeFiles:
		default:
			return false
		}
	}
	return true
}

func mcpScopesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// mcpEnsureToken 只补空 token，不碰已过期 token。
// 返回 true 表示配置被改过，调用方负责落盘（GET 也走一次，老配置才能平滑升级）。
func mcpEnsureToken() bool {
	changed := false
	cfgUpdate(func(c *Config) {
		changed = mcpEnsureTokenLocked(c)
	})
	return changed
}

func mcpEnsureTokenLocked(c *Config) bool {
	if c.MCP == nil {
		c.MCP = &MCPConfig{}
	}
	if c.MCP.Token != "" && c.MCP.TokenIssuedAt > 0 {
		return false
	}
	c.MCP.Token = newToken()
	c.MCP.TokenIssuedAt = time.Now().Unix()
	return true
}

func mcpRotateTokenLocked(c *Config) {
	if c.MCP == nil {
		c.MCP = &MCPConfig{}
	}
	c.MCP.Token = newToken()
	c.MCP.TokenIssuedAt = time.Now().Unix()
}

func mcpTokenExpiredLocked(m *MCPConfig) bool {
	if m == nil || m.Token == "" || m.TokenIssuedAt <= 0 {
		return true
	}
	return !time.Now().Before(time.Unix(m.TokenIssuedAt, 0).Add(mcpTokenTTL))
}

// mcpTokenInfo 返回专用令牌的展示信息（不生成、不轮换）。
func mcpTokenInfo() (token, expiresAt string, daysLeft int, expired bool) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	m := cfg.MCP
	if m == nil || m.Token == "" {
		return "", "", 0, true
	}
	token = m.Token
	if m.TokenIssuedAt <= 0 {
		return token, "", 0, true
	}
	exp := time.Unix(m.TokenIssuedAt, 0).Add(mcpTokenTTL)
	now := time.Now()
	expired = !now.Before(exp)
	if expired {
		return token, exp.Format(time.RFC3339), 0, true
	}
	daysLeft = int(math.Ceil(exp.Sub(now).Hours() / 24))
	return token, exp.Format(time.RFC3339), daysLeft, false
}

// mcpTokenMatches 只给 /api/mcp 用，且服务必须处于开启状态。
// 与页面令牌分开校验：MCP 令牌不能拿去读 /api/mcp/config、配置或页面。
func mcpTokenMatches(tok string) bool {
	if tok == "" {
		return false
	}
	cfgMu.Lock()
	m := cfg.MCP
	if m == nil || m.Enabled == nil || !*m.Enabled || m.Token == "" || m.TokenIssuedAt <= 0 {
		cfgMu.Unlock()
		return false
	}
	expected := m.Token
	exp := time.Unix(m.TokenIssuedAt, 0).Add(mcpTokenTTL)
	cfgMu.Unlock()
	if !time.Now().Before(exp) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(expected)) == 1
}

// mcpRequestToken 同时接受 X-EnvKit-Token 与标准 Authorization: Bearer。
// 有些 MCP 客户端只提供后者；两个入口都只对 /api/mcp 生效。
func mcpRequestToken(r *http.Request) string {
	if t := r.Header.Get("X-EnvKit-Token"); t != "" {
		return t
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return ""
}

// mcpPersist 落盘钩子。默认存 config.json；单测替换成空操作，
// 否则跑一次测试就会把真实的 mcp 段写进工作区 config.json（同 lanPersist 惯例）。
var mcpPersist = func(c Config) { saveExternalConfig(c) }

// mcpOnLocked 在已持 cfgMu 时读开关（避免 mcpOn 二次加锁死锁）。
func mcpOnLocked() bool {
	return cfg.MCP != nil && cfg.MCP.Enabled != nil && *cfg.MCP.Enabled
}

// mcpConfigView 设置页「MCP 集成」卡的唯一数据来源（GET / POST 回显共用）。
func mcpConfigView() map[string]any {
	enabled := mcpOn()
	port := listenPortCur
	if port == 0 {
		// 测试环境 / 启动早期：退回配置端口，保证 URL 仍是完整可拼的
		port = devSnap().serverPort()
	}
	tools := aiMCPTools()
	scopes := mcpEffectiveScopes()
	token, expiresAt, daysLeft, expired := mcpTokenInfo()
	url := fmt.Sprintf("http://127.0.0.1:%d/api/mcp", port)
	return map[string]any{
		"ok":         true,
		"enabled":    enabled,
		"url":        url,
		"token":      token,
		"tools":      tools,
		"tool_count": len(tools),
		"scopes":     scopes,
		// 连接配置块：后端拼好（mcpSnippet 是唯一实现），前端只负责复制。
		// 两边各拼一份 JSON 的话，形状对不上时谁也发现不了。
		"snippet": mcpSnippet(url, token),
		// 令牌与页面令牌解耦：这里把有效期如实给出去，界面照实标注。
		"token_ttl_hours":       int(mcpTokenTTL.Hours()),
		"token_ttl_days":        int(mcpTokenTTL.Hours() / 24),
		"token_expires_at":      expiresAt,
		"token_expires_in_days": daysLeft,
		"token_expired":         expired,
	}
}

// mcpSnippet 按 MCP 客户端通用格式拼连接配置。
// 独立成纯函数：单测直接断形状，不用起 HTTP。
func mcpSnippet(url, token string) string {
	// 用 map 构造再 Marshal 而不是 fmt.Sprintf 拼 JSON：
	// token 是十六进制串不会带特殊字符，但这样写连"将来加字段要转义"的坑都一起堵了。
	b, _ := json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{
			"envkit": map[string]any{
				"type":    "http",
				"url":     url,
				"headers": map[string]string{"X-EnvKit-Token": token},
			},
		},
	}, "", "  ")
	return string(b)
}
