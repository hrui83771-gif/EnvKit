package main

// agent_impact.go —— 写操作前的「影响面预演」
//
// 这不是让模型自由发挥“可能会怎样”，而是用已有事实做一次**确定性推导**：
//   - 目标服务当前是什么状态；
//   - 谁依赖它（Service.DependsOn 的反向图）；
//   - 数据库/链端是否被牵连；
//   - 最近备份够不够新；
//   - 失败后有没有回滚动作；
//   - 哪些结论其实未知。
//
// 为什么放在确认卡里，而不是只做成一个工具：
// 预演的价值在“用户点确认之前”出现。如果只给模型一个 preview_action，
// 模型可能不调；确认卡是写操作必经的关口，把影响面挂在这里，才不依赖模型自觉。
//
// 刻意不做：自然语言推测“可能影响业务”。只推导依赖图、当前状态、备份与可逆性；
// 推不出的就写“未知”，不编。

import (
	"fmt"
	"strings"
)

type impactService struct {
	ID       string
	Phase    string
	Running  bool
	Port     int
	Verified bool
	Last     string
	Source   string
}

func previewImpact(action, target string, args map[string]any) string {
	action = strings.TrimSpace(action)
	target = strings.TrimSpace(target)
	if action == "" {
		return ""
	}
	c := cfgSnapshot()
	svcs, _ := effectiveServices(c)
	state := currentRuntimeState()

	byID := map[string]impactService{}
	if state != nil {
		for name, s := range state.Services {
			byID[name] = impactService{
				ID: name, Phase: string(s.Phase), Running: s.Running, Port: s.Port,
				Verified: s.Verified, Last: s.LastVerify,
			}
		}
	}
	for _, s := range svcs {
		if _, ok := byID[s.ID]; ok {
			continue
		}
		byID[s.ID] = impactService{ID: s.ID, Source: "拓扑配置"}
	}

	// 反向依赖：谁把 target 写进了 depends_on。
	children := map[string][]string{}
	for _, s := range svcs {
		for _, dep := range s.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep != "" {
				children[dep] = append(children[dep], s.ID)
			}
		}
	}

	var b strings.Builder
	b.WriteString("影响面：" + impactActionCN(action))
	if target != "" {
		b.WriteString(" " + target)
	}
	b.WriteString("\n")

	var affected []string
	if action == "start_service" || action == "restart_service" || action == "stop_service" || action == "cleanup_processes" {
		affected = impactTargets(target)
	}
	if len(affected) > 0 {
		for _, id := range affected {
			if s, ok := byID[id]; ok {
				b.WriteString("当前：" + id + " " + impactStateText(s) + "\n")
			}
		}
	}

	deps := impactDependents(target, children, 3)
	if len(deps) > 0 {
		b.WriteString("依赖它：" + strings.Join(deps, "、") + "（会随目标一起不可用/抖动）\n")
	} else if target != "" && (action == "stop_service" || action == "restart_service" || action == "cleanup_processes") {
		b.WriteString("依赖它：未发现显式 depends_on 关系\n")
	}

	switch action {
	case "start_service":
		b.WriteString("风险：启动会占用配置端口；若端口已被别的进程占用，会失败而不是自动换端口。\n")
	case "restart_service":
		b.WriteString("风险：重启期间目标端口会中断一次；依赖它的服务会跟着短暂不可用。\n")
	case "stop_service":
		b.WriteString("风险：停止后依赖它的服务不会自动停；它们会进入“依赖已断”的故障态。\n")
	case "cleanup_processes":
		b.WriteString("风险：会结束匹配进程；若误伤非 EnvKit 托管的进程，当前服务可能被一起带走。\n")
	case "db_backup":
		db := nonEmptyStr(target, c.Projects.DBName)
		if lst := listBackups(db); len(lst) > 0 {
			last := lst[0]
			b.WriteString(fmt.Sprintf("最近备份：%s（%d 分钟前，%s）\n", last.Name, last.AgeMin, nonEmptyStr(last.Static, "无静态结论")))
			if last.Truncate {
				b.WriteString("备份风险：最近一份检测到截断，不能当作可还原备份。\n")
			}
		} else {
			b.WriteString("备份风险：没有找到该库的 .sql 备份；本次备份若失败，回滚只能靠现有数据/其他副本。\n")
		}
	case "apply_whitelist":
		b.WriteString("风险：会修改杀软白名单；不同杀软可能要求重启或管理员权限，且没有通用自动回滚。\n")
	case "sync_chain_ip":
		b.WriteString("风险：会改后端 config.toml 的 NodeURL host；改前会备份，但后端需要重读配置/重启才生效。\n")
	case "db_restore":
		b.WriteString("风险：还原会覆盖当前库；还原前的现有数据必须先有可用备份。\n")
	}

	if rb := impactRollback(action, target); rb != "" {
		b.WriteString("回滚：" + rb + "\n")
	}
	if unknown := impactUnknown(action, target, byID); unknown != "" {
		b.WriteString("未知：" + unknown + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func impactActionCN(action string) string {
	switch action {
	case "start_service":
		return "启动服务"
	case "restart_service":
		return "重启服务"
	case "stop_service":
		return "停止服务"
	case "cleanup_processes":
		return "清理进程"
	case "db_backup":
		return "备份数据库"
	case "db_restore":
		return "还原数据库"
	case "apply_whitelist":
		return "加入杀软白名单"
	case "sync_chain_ip":
		return "同步链地址"
	default:
		return action
	}
}

func impactTargets(target string) []string {
	t := strings.TrimSpace(target)
	if t == "" || t == "all" {
		return []string{"backend", "web"}
	}
	return []string{t}
}

func impactStateText(s impactService) string {
	parts := []string{}
	if s.Running {
		parts = append(parts, "running")
	} else if s.Phase != "" {
		parts = append(parts, s.Phase)
	} else {
		parts = append(parts, "未运行")
	}
	if s.Port > 0 {
		parts = append(parts, fmt.Sprintf("port=%d", s.Port))
	}
	if s.Verified {
		parts = append(parts, "已复验")
	} else if s.Last != "" {
		parts = append(parts, "最近复验："+firstLines(s.Last, 80))
	}
	if s.Source != "" {
		parts = append(parts, "来源="+s.Source)
	}
	return strings.Join(parts, "，")
}

// impactDependents 反向依赖的传递闭包。限制深度/数量，
// 避免把整个拓扑倒进确认卡；到上限就明确写“还有更多”。
func impactDependents(target string, children map[string][]string, depth int) []string {
	target = strings.TrimSpace(target)
	if target == "" || target == "all" || target == "chain" {
		return nil
	}
	seen := map[string]bool{target: true}
	var out []string
	var walk func(string, int)
	walk = func(id string, d int) {
		if d <= 0 {
			return
		}
		for _, child := range children[id] {
			if seen[child] {
				continue
			}
			seen[child] = true
			out = append(out, child)
			walk(child, d-1)
			if len(out) >= 6 {
				return
			}
		}
	}
	walk(target, depth)
	if len(out) > 8 {
		out = append(out[:8], "…")
	}
	return out
}

func impactRollback(action, target string) string {
	switch action {
	case "start_service":
		return "stop_service(" + nonEmptyStr(target, "all") + ") 可回到停止态"
	case "restart_service":
		return "start_service(" + nonEmptyStr(target, "all") + ") 可重新拉起；若起不来，按日志修复而不是反复重启"
	case "stop_service":
		return "start_service(" + nonEmptyStr(target, "all") + ") 可恢复；但依赖服务需要一并检查"
	case "cleanup_processes":
		return "无法自动恢复被结束的进程；需要按启动编排重新拉起"
	case "db_backup":
		return "备份是只读产物，不需要回滚；失败时保留现有库"
	case "db_restore":
		return "只能还原到另一份备份；还原前请先确认目标备份可用"
	case "sync_chain_ip":
		return "工具会先备份 config.toml；失败时用备份恢复后再重启后端"
	default:
		return ""
	}
}

func impactUnknown(action, target string, byID map[string]impactService) string {
	var out []string
	if (action == "start_service" || action == "restart_service" || action == "stop_service") && target != "" && target != "all" {
		if _, ok := byID[target]; !ok {
			out = append(out, "目标 "+target+" 不在拓扑里，依赖关系无法确认")
		}
	}
	if action == "db_backup" {
		out = append(out, "备份是否可在目标机还原，需要还原演练或 verify_goal 证明")
	}
	if action == "sync_chain_ip" {
		out = append(out, "后端是否必须重启才重读 NodeURL，取决于启动脚本")
	}
	return strings.Join(out, "；")
}

// aiImpactCardText 给确认卡用的完整文案。写操作必经此关口，
// 所以影响面不依赖模型是否记得调用 preview_action。
func aiImpactCardText(tool string, args map[string]any) string {
	base := aiToolCnName(tool, args)
	if p := previewImpact(tool, policyTargetOf(tool, args), args); p != "" {
		return base + "\n\n" + p
	}
	return base
}

func init() {
	aiToolRegistry["preview_action"] = aiTool{
		Desc: "写操作前做一次影响面预演：目标当前状态、谁依赖它、数据库/链端是否被牵连、" +
			"最近备份是否可用、失败后的回滚动作、以及哪些结论未知。确定性推导，不猜业务影响。只读。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "description": "要预演的写动作，如 restart_service / stop_service / db_backup / sync_chain_ip"},
			"target": map[string]any{"type": "string", "description": "目标，如 backend / web / all / 数据库名"},
		}, "required": []string{"action"}},
		Execute: func(args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			target, _ := args["target"].(string)
			text := previewImpact(action, target, nil)
			if text == "" {
				return "没有可预演的影响面（动作名或目标为空）", nil
			}
			return text, nil
		},
	}
}
