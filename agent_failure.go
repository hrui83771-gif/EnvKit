package main

// agent_failure.go —— 失败归因层：把“失败了”拆成“哪一层错了”
//
// 没有这一层时，所有失败在数据上都是同形的：Tool=restart_service, Result=fail。
// 模型下一轮只能重新猜；lessons 也只能说“这个工具以前失败过”，无法说
// “是配置读错了、解析错了、还是命令执行被环境拒绝了”。
//
// 这里的最小判据是**错误来源 + 工具性质**，不是给模型自由打标签：
//   observation —— 读不到/读错现场（文件、目录、日志）
//   fact        —— 读到了但解析不出结构事实（JSON/YAML/字段）
//   inference   —— 规则推不出结论（启动方式未识别、端口无法推断）
//   decision    —— 参数/目标/工具选择不合法
//   execution   —— 动作发出后被环境拒绝或超时（端口占用、编译失败、DB 拒绝）
//   verify      —— 动作执行了，但复验判据没通过/证据不足
//
// 归因层会进 TraceStep / PlanStepRecord，后续 lesson 可以按层召回，
// 而不是只按工具名召回。

import "strings"

const (
	causeObservation = "observation"
	causeFact        = "fact"
	causeInference   = "inference"
	causeDecision    = "decision"
	causeExecution   = "execution"
	causeVerify      = "verify"
)

func classifyFailureCause(tool string, err error, res string) string {
	if err == nil {
		return ""
	}
	text := err.Error() + "\n" + res
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return classifyFailureText(tool, text)
}

func classifyFailureText(tool, text string) string {
	text = strings.ToLower(text)
	switch {
	case containsAny(text, "参数不合规", "参数错误", "必须是", "不在白名单", "不在允许范围",
		"不存在的工具", "未知工具", "缺少参数", "invalid argument", "unknown tool"):
		return causeDecision
	case strings.HasPrefix(tool, "verify_") || containsAny(text, "复验", "未通过", "证据不足", "verified"):
		return causeVerify
	case containsAny(tool, "read_file", "list_project", "search_files", "get_logs", "get_facts",
		"get_doc", "list_docs") || containsAny(text, "读取失败", "读不到", "不存在", "未找到",
		"拒绝访问", "权限", "no such file", "not found", "permission denied"):
		return causeObservation
	case containsAny(text, "解析", "格式", "json", "yaml", "字段", "无法识别", "parse", "unmarshal"):
		return causeFact
	case containsAny(text, "推断", "未识别", "无法确定", "候选", "启动方式", "infer", "ambiguous"):
		return causeInference
	}
	// 写动作、数据库、网络、进程类默认归执行层：命令/环境拒绝，不是模型读错了。
	return causeExecution
}

// failureCauseText 给用户/模型看的中文层名。
func failureCauseText(layer string) string {
	switch layer {
	case causeObservation:
		return "观察层（读不到/读错现场）"
	case causeFact:
		return "事实层（读到了但解析不出结构）"
	case causeInference:
		return "推断层（规则推不出结论）"
	case causeDecision:
		return "决策层（参数/目标/工具选择不合法）"
	case causeExecution:
		return "执行层（动作被环境拒绝或超时）"
	case causeVerify:
		return "验证层（执行了但证据不足/判据未通过）"
	default:
		return "未归因"
	}
}
