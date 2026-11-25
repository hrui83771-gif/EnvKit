package main

// agent_diagnosis.go —— 起不来时的一次性鉴别诊断
//
// 现在的 get_diag_report 是“把所有状态摊开”，适合人自己看；
// 但对“为什么起不来”这个问题，摊开不等于判断。Agent 需要的是：
//   1. 先给一个**首要判断**（不是十个可能）；
//   2. 说清**支持它的硬证据**；
//   3. 说清**排除了什么**；
//   4. 给一个**最小验证动作**，而不是“先重启试试”。
//
// 本工具只做确定性归并：进程/端口/日志/项目画像/版本要求/DB 状态。
// 它不启动、不停止、不改任何东西；结论里不确定的部分明确写“不确定”。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func init() {
	aiToolRegistry["diagnose_startup"] = aiTool{
		Desc: "服务起不来时做一次鉴别诊断：综合进程、候选端口、端口占用者、日志尾部、" +
			"项目画像、组件版本要求、数据库连接，给出排序后的首要判断、证据、已排除项和最小验证动作。" +
			"只读，不启动/停止任何服务。用户说“起不来/启动失败/端口不通”时优先用它，而不是反复 restart。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"service": map[string]any{"type": "string", "enum": []string{"web", "backend", "all"},
				"description": "要诊断的服务，默认 all"},
		}, "required": []string{}},
		Execute: func(args map[string]any) (string, error) {
			svc, _ := args["service"].(string)
			if strings.TrimSpace(svc) == "" {
				svc = "all"
			}
			return diagnoseStartup(svc), nil
		},
	}
}

type startupFinding struct {
	Title  string
	Score  int
	Why    []string
	Verify string
}

// buildArtifactPath 找 Maven 的构建产物目录（target/classes 优先，其次 target）。
// “零日志 + 端口没监听 + 没有 target”基本等价于还没走到起端口，
// 这比笼统说“证据不足”有用得多。
func buildArtifactPath(brief projectBrief) string {
	for _, root := range brief.Roots {
		for _, rel := range []string{"target/classes", "target"} {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if info, err := os.Stat(p); err == nil && info.IsDir() {
				return p
			}
		}
	}
	return ""
}

func briefHasKind(brief projectBrief, kind string) bool {
	for _, k := range brief.Kinds {
		if strings.EqualFold(k, kind) {
			return true
		}
	}
	return false
}

func diagnoseStartup(service string) string {
	service = strings.TrimSpace(strings.ToLower(service))
	if service != "web" && service != "backend" && service != "all" {
		return "诊断失败：service 只能是 web / backend / all"
	}
	targets := []string{"backend", "web"}
	if service != "all" {
		targets = []string{service}
	}
	var b strings.Builder
	for _, target := range targets {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(diagnoseOneStartup(target))
	}
	return strings.TrimRight(b.String(), "\n")
}

func diagnoseOneStartup(target string) string {
	label := svcLabel(target)
	st := currentRuntimeState()
	alive, pid := svcAlive(target)
	ports := svcPortsFn(target)
	port := firstListeningPort(ports)
	owner := ""
	if port > 0 {
		owner = portOwner(port)
	}
	code := 0
	if port > 0 {
		code = httpStatusCode(httpProbe(port))
	}
	logTail := strings.TrimSpace(svcLogTail(target, 18))

	var svcState ServiceState
	dbConnected, dbExists, dbMsg := false, false, ""
	if st != nil {
		svcState = st.Services[target]
		dbConnected, dbExists, dbMsg = st.DB.Connected, st.DB.DBExists, st.DB.Msg
	}

	brief := buildProjectBrief(projectRoots())
	reqs := checkAllEnvReq()

	var findings []startupFinding
	hard := []string{}
	excluded := []string{}

	hard = append(hard, fmt.Sprintf("进程存活=%v（pid=%d），候选端口=%v，当前监听=%d，占用者=%s，HTTP=%d",
		alive, pid, ports, port, nonEmptyStr(owner, "无"), code))
	if svcState.Phase != "" {
		hard = append(hard, "Runtime 判定 phase="+string(svcState.Phase)+
			"，上次复验="+nonEmptyStr(svcState.LastVerify, "无")+
			"，上次错误="+nonEmptyStr(svcState.LastErr, "无"))
	}

	if logTail != "" {
		last := lastNonEmptyLine(logTail)
		hard = append(hard, "日志末行："+firstLines(last, 180))
	} else {
		hard = append(hard, "日志尾部为空（可能还没产生日志，或日志路径不在项目目录）")
	}

	buildArt := ""
	if briefHasKind(brief, "maven") {
		buildArt = buildArtifactPath(brief)
		if buildArt != "" {
			hard = append(hard, "Maven 构建产物存在："+buildArt)
		} else {
			hard = append(hard, "未发现 Maven 构建产物（target/）")
		}
	}

	// 1) 端口冲突：进程没起来，但候选端口被别的进程占着。
	if !alive && port > 0 && owner != "" && !svcOwnerAcceptable(owner, svcExpectProcs(target)) {
		findings = append(findings, startupFinding{
			Title: "端口被其他进程占用（不是本项目）",
			Score: 90,
			Why: []string{
				fmt.Sprintf("候选端口 %d 正在监听，占用者是 %s", port, owner),
				fmt.Sprintf("该占用者不属于 %s 的预期进程，EnvKit 无法把端口判给本服务", label),
			},
			Verify: "先确认这个进程是不是另一个 EnvKit/旧服务；是的话停掉它，或改本项目端口，不要反复重启。",
		})
	} else if !alive && port > 0 && owner != "" {
		excluded = append(excluded, fmt.Sprintf("端口 %d 的占用者 %s 属于本服务预期进程，不是外来冲突", port, owner))
	}

	// 2) 日志里的硬错误：编译、依赖、数据库、链端。
	lowerLog := strings.ToLower(logTail)
	switch {
	case strings.Contains(lowerLog, "compilation error") || strings.Contains(lowerLog, "compilation failure") ||
		strings.Contains(lowerLog, "javac") || strings.Contains(lowerLog, "maven") && strings.Contains(lowerLog, "error"):
		findings = append(findings, startupFinding{
			Title:  "编译失败（构建阶段就没过）",
			Score:  88,
			Why:    []string{"日志出现编译/构建错误", "这类失败重启多少次都不会变，必须先修构建"},
			Verify: "先看完整构建日志里的第一个 error；确认 JDK/Maven 版本和项目 target 是否匹配。",
		})
	case strings.Contains(lowerLog, "cannot find module") || strings.Contains(lowerLog, "npm err") ||
		strings.Contains(lowerLog, "node_modules"):
		findings = append(findings, startupFinding{
			Title:  "前端依赖未安装/不完整",
			Score:  86,
			Why:    []string{"日志出现 node_modules / Cannot find module / npm ERR", fmt.Sprintf("画像 NodeModules=%v", brief.NodeModules)},
			Verify: "先在前端目录执行 npm install，再启动；不要先怀疑端口。",
		})
	case strings.Contains(lowerLog, "communications link failure") || strings.Contains(lowerLog, "connection refused") ||
		strings.Contains(lowerLog, "access denied") || strings.Contains(lowerLog, "unknown database") ||
		strings.Contains(lowerLog, "could not connect"):
		findings = append(findings, startupFinding{
			Title:  "数据库连接失败/库不存在",
			Score:  85,
			Why:    []string{"日志出现数据库连接/认证/库不存在错误", fmt.Sprintf("当前 db.connected=%v，db.exists=%v", dbConnected, dbExists)},
			Verify: "先执行 db_check 确认库存在与账号权限，不要先重启后端。",
		})
	case strings.Contains(lowerLog, "port") && (strings.Contains(lowerLog, "already in use") || strings.Contains(lowerLog, "bind")):
		findings = append(findings, startupFinding{
			Title:  "端口绑定失败",
			Score:  82,
			Why:    []string{"日志出现 already in use / bind 失败", "重启前要先查清占用者，否则会重复失败"},
			Verify: "用端口扫描确认占用进程；换端口或停掉旧进程，不要盲目重启。",
		})
	}

	// 3) 进程在但端口没起来：编译/启动慢或端口配置不符。
	if alive && port == 0 {
		findings = append(findings, startupFinding{
			Title: "进程在，但候选端口都没监听",
			Score: 70,
			Why: []string{
				fmt.Sprintf("进程存活，pid=%d", pid),
				"可能是编译/启动还没完成，也可能是配置端口不在候选列表里",
			},
			Verify: "先等一个启动窗口并看日志是否继续前进；若日志停了，查配置端口与 scan_ports。",
		})
	}

	// 4) 端口在、进程在，但 HTTP 5xx：服务自报异常。
	if alive && port > 0 && code >= 500 {
		findings = append(findings, startupFinding{
			Title:  "服务端自报 HTTP 5xx（起来了但功能坏了）",
			Score:  80,
			Why:    []string{fmt.Sprintf("端口 %d 在监听、进程存活，但 HTTP 返回 %d", port, code), "这不是端口问题，是应用内部/依赖问题"},
			Verify: "先看应用日志里的异常栈和最近一次配置变更，不要用重启掩盖 5xx。",
		})
	}

	// 5) 版本/组件不满足：能装但版本不够，编译或启动会直接失败。
	for _, r := range reqs {
		if r.Status == reqTooLow || r.Status == reqNotInstall {
			findings = append(findings, startupFinding{
				Title:  fmt.Sprintf("%s 版本/安装不满足：要求 %s，实际 %s", r.Component, orNone(r.Required), orNone(r.Actual)),
				Score:  75,
				Why:    []string{nonEmptyStr(r.Why, "组件不满足项目声明")},
				Verify: nonEmptyStr(r.Action, "先按项目要求补齐组件版本，再启动。"),
			})
		}
	}

	// 6) 画像显示前端依赖没装，且目标含 web。
	if target == "web" && !brief.NodeModules {
		findings = append(findings, startupFinding{
			Title:  "前端依赖未安装（画像 NodeModules=false）",
			Score:  78,
			Why:    []string{"项目画像没有发现 node_modules", "此时 npm run 必然失败，先别查端口"},
			Verify: "在前端目录执行 npm install；装完再启动。",
		})
	}

	// 7) 数据库未连接，且目标是 backend：后端启动常直接依赖 DB。
	if target == "backend" && st != nil && !dbConnected {
		findings = append(findings, startupFinding{
			Title:  "数据库未连接（后端启动依赖它）",
			Score:  74,
			Why:    []string{"db.connected=false", nonEmptyStr(dbMsg, "数据库探针没有给出成功证据")},
			Verify: "先 db_check 确认 MySQL 可达、库存在、账号密码正确；再谈后端。",
		})
	}

	// 8) Maven 项目：没进程、没端口、没日志、也没构建产物 —— 大概率还没走到起端口。
	if target == "backend" && !alive && port == 0 && logTail == "" && briefHasKind(brief, "maven") && buildArt == "" {
		findings = append(findings, startupFinding{
			Title: "可能从未完成构建（没有任何 target 产物）",
			Score: 78,
			Why: []string{
				"进程没起来、候选端口全没监听、启动日志为空",
				"项目画像含 Maven，但目录里没有 target/target/classes",
				"这三项同时成立时，更像构建阶段就退出了，而不是起来后端口冲突",
			},
			Verify: "在 server 目录前台跑 mvnw.cmd -v（确认 wrapper 可用），再跑 mvnw.cmd spring-boot:run，只看第一条 ERROR；先不要改端口或依赖。",
		})
	}

	// 9) 完全没证据：不要装作知道。
	if len(findings) == 0 {
		findings = append(findings, startupFinding{
			Title: "证据不足，不能确定首要原因",
			Score: 10,
			Why: []string{
				"进程/端口/日志/版本/DB 都没有形成一条能指向单一原因的硬证据",
				"此时反复重启只会制造更多噪声",
			},
			Verify: "先跑 run_detection + get_logs 取完整启动日志，再按第一条 error 定位。",
		})
	}

	// 排序：分数高的优先；同分保持稳定。
	for i := 0; i < len(findings); i++ {
		for j := i + 1; j < len(findings); j++ {
			if findings[j].Score > findings[i].Score {
				findings[i], findings[j] = findings[j], findings[i]
			}
		}
	}
	if len(findings) > 3 {
		findings = findings[:3]
	}

	var b strings.Builder
	b.WriteString("启动诊断：" + label + "\n")
	b.WriteString("首要判断：" + findings[0].Title + "\n")
	b.WriteString("证据：\n")
	for _, e := range hard {
		b.WriteString("- " + e + "\n")
	}
	b.WriteString("为什么是它：\n")
	for _, w := range findings[0].Why {
		b.WriteString("- " + w + "\n")
	}
	if len(findings) > 1 {
		b.WriteString("次可能（先别同时改）：\n")
		for _, f := range findings[1:] {
			b.WriteString("- " + f.Title + "（" + fmt.Sprint(f.Score) + "）\n")
		}
	}
	if len(excluded) > 0 {
		b.WriteString("已排除：\n")
		for _, e := range excluded {
			b.WriteString("- " + e + "\n")
		}
	}
	b.WriteString("最小验证：" + findings[0].Verify + "\n")
	b.WriteString("不要先做：反复 restart_service；在没有验证前同时改端口、依赖、版本。")
	return b.String()
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}
