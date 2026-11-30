package main

// ai_preverify.go —— 服务类问句的只读复验预检。
//
// 评测里有一类反复出现的问题：AI 看了服务状态、日志和项目文件，却没有调用
// verify_environment，结论只能靠自己推断。8 轮专项复验失败全部属于这一类
// （crash_on_next 3 轮、fake_listen 2 轮、slow_start 3 轮）。
//
// 这里把“服务类问句先验一次”做成确定性预检，而不是再加一段提示词：
//   - 提示词只能劝模型，弱指令模型会跳过；
//   - 预检在模型第一次请求之前执行，结果作为普通工具结果垫在提问之前；
//   - 不改全局系统提示词，缓存前缀不动。
//
// 只对**服务**问句生效；数据库/链端有各自的检查工具，不能拿
// verify_environment(db) 冒充数据库连通性。

import "strings"

// aiPreverifyTarget 判断这一轮是否要先做一次服务复验，以及验哪个目标。
//
// 命中条件：用户提到服务类对象（后端/前端/服务/接口/进程/端口），并且不是
// “先别执行”的询问回合。显式恢复回合交给 aiRepairTurn 的恢复提示处理，
// 那里已经要求动作后复验；这里不重复预检。
func aiPreverifyTarget(msgs []aiMsg) string {
	t := strings.ToLower(aiRepairUserText(msgs))
	if t == "" || aiInquiryOnly(t) || aiRepairTurn(msgs) || aiRecallQuestion(t) {
		return ""
	}
	// 预检结果要垫在真实提问之前：模型仍以用户问题收尾，
	// 与“环境快照插在提问前”的既有顺序一致，历史前缀也不被改写。
	service := containsAny(t, "后端", "后台", "前端", "前台", "服务", "接口",
		"进程", "端口", "server", "api")
	if !service {
		return ""
	}
	// 明确只说前端时验 web；其余服务类问句默认验 backend。
	// “前后端”同时出现时优先 backend：恢复/启动的主路径通常先查后端。
	if containsAny(t, "前端", "前台", "web") &&
		!containsAny(t, "后端", "后台", "server", "api", "接口", "进程", "端口") {
		return "web"
	}
	return "backend"
}

// aiInsertBeforeLastAsk 把预检结果垫在最后一条真实提问之前。
// 如果最后一条不是用户消息（例如已经被工具结果改写），就按普通追加处理。
func aiInsertBeforeLastAsk(msgs []aiMsg, m aiMsg) []aiMsg {
	if len(msgs) == 0 || msgs[len(msgs)-1].Role != "user" {
		return append(msgs, m)
	}
	out := make([]aiMsg, 0, len(msgs)+1)
	out = append(out, msgs[:len(msgs)-1]...)
	out = append(out, m, msgs[len(msgs)-1])
	return out
}
