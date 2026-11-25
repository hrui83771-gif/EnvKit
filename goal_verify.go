package main

// goal_verify.go —— 目标级验收（Harness 的“做完”定义）
//
// verify.go 回答的是“环境恢没恢复”：端口在听、HTTP 有响应、备份能还原、链在出块。
// 它回答不了“用户的目标达没达成”：对一套毕设项目来说，后端进程在 ≠ 登录能拿到 token，
// 数据库连得上 ≠ 表结构导入成功、关键表有数据。
//
// 这里补的是**业务语义层**，但刻意不做成“自动理解业务”的魔法：
// 由调用方给出可执行检查项（服务 / HTTP / 数据库表数据量），工具只负责客观执行、
// 收集证据、给三态结论。模型不能再用“进程在跑”冒充“项目能用”。
//
// 三类检查都只读：
//   service  复用 verifyService，判据仍是端口 + 存活 + HTTP + 属主；
//   http     只允许本机/私网地址，避免把验收工具变成 SSRF 跳板；
//   db_table 只执行 SELECT COUNT(*)，表名经 quoteIdent 转义，会话 READ ONLY。

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GoalCheck 一条目标级验收项。
type GoalCheck struct {
	Kind         string `json:"kind"` // service | http | db_table
	Service      string `json:"service,omitempty"`
	URL          string `json:"url,omitempty"`
	ExpectStatus int    `json:"expect_status,omitempty"`
	Contains     string `json:"contains,omitempty"`
	Database     string `json:"database,omitempty"`
	Table        string `json:"table,omitempty"`
	MinRows      int    `json:"min_rows,omitempty"`
}

// GoalCheckResult 单项结果。Verified 与 OpResult 的三态语义一致：
// 失败、执行了但没验到、已确认通过，不能压成布尔。
type GoalCheckResult struct {
	Check    GoalCheck `json:"check"`
	OK       bool      `json:"ok"`
	Unknown  bool      `json:"unknown"`
	Evidence []string  `json:"evidence,omitempty"`
	ErrKind  string    `json:"err_kind,omitempty"`
	Cause    string    `json:"cause_layer,omitempty"`
}

type GoalVerification struct {
	Goal    string            `json:"goal"`
	Passed  bool              `json:"passed"`
	Unknown bool              `json:"unknown"`
	Checks  []GoalCheckResult `json:"checks"`
	At      string            `json:"at"`
}

func init() {
	aiToolRegistry["verify_goal"] = aiTool{
		Desc: "按**用户目标**做业务级验收，而不是只看进程/端口。支持三类只读检查：" +
			"service（复用服务复验：端口+存活+HTTP+属主）、http（URL 状态码/正文包含）、" +
			"db_table（表是否存在且行数达到下限）。用于回答“这套项目到底能不能用/能不能演示”。" +
			"全部检查通过才返回成功；任一失败返回错误并附分项证据。只读，无需确认。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"goal": map[string]any{"type": "string", "description": "要验收的目标，如“毕设能登录并看到课程列表”"},
			"checks": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": 10,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"kind":          map[string]any{"type": "string", "enum": []string{"service", "http", "db_table"}},
						"service":       map[string]any{"type": "string", "description": "kind=service：目前只支持 web / backend（复用服务复验）"},
						"url":           map[string]any{"type": "string", "description": "kind=http：只允许本机或私网地址"},
						"expect_status": map[string]any{"type": "integer", "description": "kind=http：期望 HTTP 状态码，默认 200"},
						"contains":      map[string]any{"type": "string", "description": "kind=http：正文必须包含的字符串（可空）"},
						"database":      map[string]any{"type": "string", "description": "kind=db_table：库名，留空用程序配置的目标库"},
						"table":         map[string]any{"type": "string", "description": "kind=db_table：表名"},
						"min_rows":      map[string]any{"type": "integer", "description": "kind=db_table：最少行数，默认 1"},
					},
					"required": []string{"kind"},
				},
			},
		}, "required": []string{"goal", "checks"}},
		Execute: func(args map[string]any) (string, error) {
			goal, _ := args["goal"].(string)
			raw, _ := args["checks"].([]any)
			checks := make([]GoalCheck, 0, len(raw))
			for _, r := range raw {
				m, ok := r.(map[string]any)
				if !ok {
					continue
				}
				c := GoalCheck{}
				c.Kind, _ = m["kind"].(string)
				c.Service, _ = m["service"].(string)
				c.URL, _ = m["url"].(string)
				c.Database, _ = m["database"].(string)
				c.Table, _ = m["table"].(string)
				c.Contains, _ = m["contains"].(string)
				if n, ok := m["expect_status"].(float64); ok {
					c.ExpectStatus = int(n)
				}
				if n, ok := m["min_rows"].(float64); ok {
					c.MinRows = int(n)
				}
				checks = append(checks, c)
			}
			return runGoalVerification(goal, checks)
		},
	}
}

func runGoalVerification(goal string, checks []GoalCheck) (string, error) {
	if len(checks) == 0 {
		return "", fmt.Errorf("目标验收至少需要一条检查")
	}
	res := GoalVerification{Goal: strings.TrimSpace(goal), Passed: true, At: time.Now().Format("2006-01-02 15:04:05")}
	var b strings.Builder
	b.WriteString("目标验收：" + nonEmptyStr(res.Goal, "（未命名）") + "\n")
	for i, c := range checks {
		cr := runGoalCheck(c)
		res.Checks = append(res.Checks, cr)
		if !cr.OK {
			res.Passed = false
		}
		if cr.Unknown {
			res.Unknown = true
		}
		mark := "PASS"
		if !cr.OK {
			mark = "FAIL"
			if cr.Unknown {
				mark = "UNKNOWN"
			}
		}
		b.WriteString(fmt.Sprintf("[%d] %s", i+1, goalCheckLabel(c)))
		b.WriteString(" — " + mark)
		if cr.ErrKind != "" {
			b.WriteString(" · " + cr.ErrKind)
		}
		if cr.Cause != "" {
			b.WriteString(" · 归因=" + failureCauseText(cr.Cause))
		}
		b.WriteString("\n")
		for _, e := range cr.Evidence {
			b.WriteString("    证据：" + firstLines(e, 180) + "\n")
		}
	}
	if res.Passed {
		b.WriteString("结论：已复验通过（目标级）")
		return strings.TrimRight(b.String(), "\n"), nil
	}
	if res.Unknown {
		b.WriteString("结论：未复验（有检查无法执行或已执行未验到，不能判成功）")
	} else {
		b.WriteString("结论：复验未通过（目标未达成）")
	}
	return "", fmt.Errorf("%s", strings.TrimRight(b.String(), "\n"))
}

func goalCheckLabel(c GoalCheck) string {
	switch c.Kind {
	case "service":
		return "service(" + c.Service + ")"
	case "http":
		return "http(" + c.URL + ")"
	case "db_table":
		return "db_table(" + nonEmptyStr(c.Database, "当前库") + "." + c.Table + ")"
	default:
		return c.Kind
	}
}

func runGoalCheck(c GoalCheck) GoalCheckResult {
	switch c.Kind {
	case "service":
		return goalCheckService(c)
	case "http":
		return goalCheckHTTP(c)
	case "db_table":
		return goalCheckDBTable(c)
	default:
		return GoalCheckResult{Check: c, ErrKind: "未知检查类型", Cause: causeDecision,
			Evidence: []string{"kind 必须是 service / http / db_table"}}
	}
}

func goalCheckService(c GoalCheck) GoalCheckResult {
	svc := strings.TrimSpace(c.Service)
	if svc == "" {
		return GoalCheckResult{Check: c, ErrKind: "缺少 service", Cause: causeDecision}
	}
	if svc != "web" && svc != "backend" {
		return GoalCheckResult{Check: c, ErrKind: "不支持的 service", Cause: causeDecision,
			Evidence: []string{"目前只支持 web / backend；数据库用 db_table，链端用 verify_environment"}}
	}
	vr := verifyService(svc, 5*time.Second)
	res := GoalCheckResult{Check: c, OK: vr.Ok && vr.Verified, Evidence: append([]string(nil), vr.Evidence...)}
	if vr.Ok && !vr.Verified {
		// 三态中间档：动作发生了、进程/端口在，但没被证明健康。
		// 不能当成功，也不该当“执行失败”——它是“已执行未验证”。
		res.Unknown = true
	}
	if vr.ErrKind != "" {
		res.ErrKind = vr.ErrKind
		res.Cause = causeVerify
	}
	if !res.OK {
		res.Cause = causeVerify
	}
	return res
}

func goalCheckHTTP(c GoalCheck) GoalCheckResult {
	raw := strings.TrimSpace(c.URL)
	if raw == "" {
		return GoalCheckResult{Check: c, ErrKind: "缺少 url", Cause: causeDecision}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return GoalCheckResult{Check: c, ErrKind: "URL 不合法", Cause: causeDecision,
			Evidence: []string{errText(err, "需要 http(s)://host[:port]/path")}}
	}
	if !goalProbeHostAllowed(u.Hostname()) {
		return GoalCheckResult{Check: c, ErrKind: "只允许本机或私网地址", Cause: causeDecision,
			Evidence: []string{"拒绝探测 " + u.Hostname() + "：目标验收不应成为外网探测入口"}}
	}
	expect := c.ExpectStatus
	if expect <= 0 {
		expect = 200
	}
	resp, err := httpDirect.Get(raw)
	if err != nil {
		return GoalCheckResult{Check: c, ErrKind: "HTTP 请求失败", Cause: causeExecution, Unknown: true,
			Evidence: []string{err.Error()}}
	}
	defer resp.Body.Close()
	ev := []string{fmt.Sprintf("HTTP %d（期望 %d）", resp.StatusCode, expect)}
	ok := resp.StatusCode == expect
	if !ok {
		res := GoalCheckResult{Check: c, OK: false, ErrKind: "状态码不符", Cause: causeVerify, Evidence: ev}
		return res
	}
	if strings.TrimSpace(c.Contains) != "" {
		body, rerr := readLimited(resp.Body, 1<<20)
		if rerr != nil {
			return GoalCheckResult{Check: c, ErrKind: "读取响应失败", Cause: causeObservation, Unknown: true,
				Evidence: append(ev, rerr.Error())}
		}
		if !strings.Contains(body, c.Contains) {
			ev = append(ev, fmt.Sprintf("正文未包含 %q", c.Contains))
			return GoalCheckResult{Check: c, OK: false, ErrKind: "正文不匹配", Cause: causeVerify, Evidence: ev}
		}
		ev = append(ev, fmt.Sprintf("正文包含 %q", c.Contains))
	}
	return GoalCheckResult{Check: c, OK: true, Evidence: ev}
}

func goalCheckDBTable(c GoalCheck) GoalCheckResult {
	table, err := quoteIdent(strings.TrimSpace(c.Table))
	if err != nil {
		return GoalCheckResult{Check: c, ErrKind: "表名不合法", Cause: causeDecision, Evidence: []string{err.Error()}}
	}
	db := strings.TrimSpace(c.Database)
	if db == "" {
		db = cfgSnapshot().Projects.DBName
	}
	sql := "SELECT COUNT(*) AS n FROM " + table
	_, rows, err := readOnlyExec(db, sql)
	if err != nil {
		return GoalCheckResult{Check: c, ErrKind: "数据库查询失败", Cause: causeExecution, Unknown: true,
			Evidence: []string{err.Error()}}
	}
	if len(rows) == 0 || len(rows[0]) == 0 {
		return GoalCheckResult{Check: c, ErrKind: "查询无结果", Cause: causeFact, Unknown: true,
			Evidence: []string{"COUNT(*) 没有返回行"}}
	}
	n, err := strconv.Atoi(strings.TrimSpace(rows[0][0]))
	if err != nil {
		return GoalCheckResult{Check: c, ErrKind: "行数解析失败", Cause: causeFact, Unknown: true,
			Evidence: []string{"返回值不是整数：" + rows[0][0]}}
	}
	min := c.MinRows
	if min <= 0 {
		min = 1
	}
	ev := []string{fmt.Sprintf("表 %s 行数 %d（下限 %d）", c.Table, n, min)}
	if n < min {
		return GoalCheckResult{Check: c, OK: false, ErrKind: "数据量不足", Cause: causeVerify, Evidence: ev}
	}
	return GoalCheckResult{Check: c, OK: true, Evidence: ev}
}

func goalProbeHostAllowed(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func readLimited(r io.Reader, n int64) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, n))
	return string(b), err
}

func errText(err error, fallback string) string {
	if err != nil {
		return err.Error()
	}
	return fallback
}
