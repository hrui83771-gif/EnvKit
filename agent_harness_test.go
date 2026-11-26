package main

// agent_harness_test.go —— 新增 Harness 结构件的确定性测试。
//
// 这些测试不依赖真实上游模型，也不依赖本机 MySQL：
//   - ActionPlan 测声明/匹配/偏离/落盘快照；
//   - 失败归因测六层的分类边界；
//   - GoalVerify 测 HTTP 业务探针与 URL 边界；
//   - Fact ledger 测渲染与关键事实字段。
//
// 真正的服务/数据库验收由 verify_goal 的 service/db_table 分支在集成环境跑，
// 这里只固定“判据不能被文案自由发挥”的部分。

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAgentPlanTracksDeviation(t *testing.T) {
	cleanup := aiAgentPlanBind(&AgentPlanRecord{})
	defer cleanup()

	out, err := aiAgentPlanDeclare("把后端起起来并确认端口", []AgentPlanStep{
		{Tool: "start_service", Target: "backend", Why: "先恢复后端", ExpectedEvidence: []string{"端口监听", "HTTP 握手"}},
		{Tool: "verify_goal", Target: "backend", Why: "确认目标达成", ExpectedEvidence: []string{"目标验收 PASS"}},
	})
	if err != nil {
		t.Fatalf("登记计划失败：%v", err)
	}
	if !strings.Contains(out, "不是审批") {
		t.Fatalf("计划返回没有说明非审批语义：%s", out)
	}

	aiAgentPlanObserve("start_service", "backend", true)
	aiAgentPlanResult("start_service", "backend", true, "已启动 pid=123", "")

	// 计划外的写操作：必须被记录，但不能阻断执行。
	aiAgentPlanObserve("stop_service", "backend", true)

	snap := aiAgentPlanSnapshot()
	if snap == nil {
		t.Fatal("计划快照为空")
	}
	if len(snap.Steps) != 2 {
		t.Fatalf("计划步数 = %d，期望 2", len(snap.Steps))
	}
	if snap.Steps[0].Status != "done" {
		t.Fatalf("第一步状态 = %q，期望 done", snap.Steps[0].Status)
	}
	if len(snap.Deviations) != 1 {
		t.Fatalf("偏离数 = %d，期望 1", len(snap.Deviations))
	}
	if !strings.Contains(snap.Deviations[0].Reason, "不在已登记计划内") {
		t.Fatalf("偏离原因不对：%s", snap.Deviations[0].Reason)
	}

	// 已经执行过一步后不允许整张替换，避免“已完成步骤”失去归属。
	if _, err := aiAgentPlanDeclare("换一个计划", []AgentPlanStep{{Tool: "stop_service", Target: "backend"}}); err == nil {
		t.Fatal("计划开始执行后仍允许整张替换")
	}
}

func TestAgentPlanRequiresBind(t *testing.T) {
	// 不 bind：模拟在 AI 回合外调用 propose_plan。
	if _, err := aiAgentPlanDeclare("无回合计划", []AgentPlanStep{{Tool: "get_logs"}}); err == nil {
		t.Fatal("回合外登记计划应失败")
	}
}

func TestAgentPlanReadOnlyOutsidePlanIsNotDeviation(t *testing.T) {
	cleanup := aiAgentPlanBind(&AgentPlanRecord{})
	defer cleanup()
	if _, err := aiAgentPlanDeclare("查日志后启动", []AgentPlanStep{
		{Tool: "start_service", Target: "backend"},
	}); err != nil {
		t.Fatal(err)
	}
	// 计划只写了启动；中间临时查日志是合理探索，不应记偏离。
	aiAgentPlanObserve("get_logs", "start", false)
	snap := aiAgentPlanSnapshot()
	if len(snap.Deviations) != 0 {
		t.Fatalf("只读探索被误记为偏离：%+v", snap.Deviations)
	}
}

func TestClassifyFailureCause(t *testing.T) {
	cases := []struct {
		name string
		tool string
		err  error
		res  string
		want string
	}{
		{"读文件失败", "read_file", errors.New("读取失败：no such file"), "", causeObservation},
		{"JSON解析失败", "get_system_state", errors.New("JSON 解析失败"), "", causeFact},
		{"启动方式未识别", "start_service", errors.New("启动方式未识别，无法确定入口"), "", causeInference},
		{"参数不合规", "start_service", errors.New("参数不合规：service 必须是 web/backend/all"), "", causeDecision},
		{"端口占用", "start_service", errors.New("端口 8080 被占用"), "", causeExecution},
		{"复验未通过", "verify_goal", errors.New("复验未通过：目标未达成"), "", causeVerify},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := classifyFailureCause(c.tool, c.err, c.res); got != c.want {
				t.Fatalf("归因 = %q，期望 %q", got, c.want)
			}
		})
	}
}

func TestGoalHTTPCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("envkit-ok"))
	}))
	defer srv.Close()

	pass := goalCheckHTTP(GoalCheck{Kind: "http", URL: srv.URL + "/", ExpectStatus: 200, Contains: "envkit-ok"})
	if !pass.OK || pass.Unknown {
		t.Fatalf("正常 HTTP 检查应 PASS：%+v", pass)
	}
	if len(pass.Evidence) == 0 || !strings.Contains(strings.Join(pass.Evidence, "；"), "正文包含") {
		t.Fatalf("PASS 缺少正文证据：%+v", pass.Evidence)
	}

	fail := goalCheckHTTP(GoalCheck{Kind: "http", URL: srv.URL + "/bad", ExpectStatus: 200})
	if fail.OK {
		t.Fatalf("500 响应不应 PASS：%+v", fail)
	}
	if fail.Cause != causeVerify {
		t.Fatalf("状态码不符归因 = %q，期望 %q", fail.Cause, causeVerify)
	}

	// 连不上属于“已执行、未验到”，不能混成“业务失败”。
	unknown := goalCheckHTTP(GoalCheck{Kind: "http", URL: "http://127.0.0.1:1/", ExpectStatus: 200})
	if unknown.OK || !unknown.Unknown {
		t.Fatalf("连接失败应为 UNKNOWN：%+v", unknown)
	}
}

func TestGoalVerificationAggregates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	out, err := runGoalVerification("项目可演示", []GoalCheck{
		{Kind: "http", URL: srv.URL + "/", ExpectStatus: 200, Contains: "ok"},
	})
	if err != nil {
		t.Fatalf("目标验收应通过：%v\n%s", err, out)
	}
	if !strings.Contains(out, "已复验通过（目标级）") {
		t.Fatalf("通过结论缺少目标级措辞：%s", out)
	}

	_, err = runGoalVerification("项目可演示", []GoalCheck{
		{Kind: "http", URL: srv.URL + "/", ExpectStatus: 500},
	})
	if err == nil {
		t.Fatal("状态码不符时目标验收不应返回成功")
	}
	if !strings.Contains(err.Error(), "复验未通过") {
		t.Fatalf("失败结论缺少“复验未通过”：%v", err)
	}
}

func TestGoalProbeHostBoundary(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1", "::1", "192.168.1.10", "10.0.0.5"} {
		if !goalProbeHostAllowed(host) {
			t.Fatalf("本机/私网地址 %q 被拒绝", host)
		}
	}
	for _, host := range []string{"example.com", "8.8.8.8", "1.1.1.1"} {
		if goalProbeHostAllowed(host) {
			t.Fatalf("外网地址 %q 不应放行", host)
		}
	}
}

func TestGoalDBTableRejectsBadIdentifier(t *testing.T) {
	res := goalCheckDBTable(GoalCheck{Kind: "db_table", Table: "bad;drop"})
	if res.OK || res.Cause != causeDecision {
		t.Fatalf("非法表名应被决策层拒绝：%+v", res)
	}
}

func TestAgentFactsBuild(t *testing.T) {
	facts := agentFacts()
	if len(facts) == 0 {
		t.Fatal("事实账本为空")
	}
	keys := map[string]bool{}
	for _, f := range facts {
		keys[f.Key] = true
		if f.Key == "" {
			t.Fatal("存在空 key 的事实")
		}
	}
	for _, want := range []string{"runtime.phase", "env.ready", "db.connected", "chain.node_alive"} {
		if !keys[want] {
			t.Fatalf("事实账本缺少 %q；实际 keys=%v", want, keys)
		}
	}
}

func TestAgentFactLinesCarryProvenance(t *testing.T) {
	lines := agentFactLines([]AgentFact{
		{Key: "service.backend.phase", Value: "running", Source: "runtime", ObservedAt: "2026-11-25 10:00:00", TTLSeconds: 15},
		{Key: "service.backend.depends_on", Value: []string{"mysql"}, Source: "config", Confidence: 1},
		{Key: "db.connected", Value: false, Source: "probe", Stale: true},
	})
	for _, want := range []string{"source=runtime", "source=config", "STALE", "depends_on", "mysql"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("事实渲染缺少 %q：\n%s", want, lines)
		}
	}
}

func TestHarnessToolsRegisteredReadOnly(t *testing.T) {
	t.Logf("registered tools = %d", len(aiToolRegistry))
	for _, name := range []string{"get_facts", "propose_plan", "verify_goal", "preview_action", "diagnose_startup"} {
		tool, ok := aiToolRegistry[name]
		if !ok {
			t.Fatalf("工具 %s 未注册", name)
		}
		if tool.Write {
			t.Fatalf("%s 不应是写工具：它只读/只登记计划", name)
		}
	}
}

func TestImpactPreviewRestart(t *testing.T) {
	text := previewImpact("restart_service", "backend", nil)
	for _, want := range []string{"影响面", "backend", "风险", "回滚", "start_service(backend)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("影响面缺少 %q：\n%s", want, text)
		}
	}
}

func TestImpactPreviewUnknownTarget(t *testing.T) {
	text := previewImpact("stop_service", "no-such-service", nil)
	if !strings.Contains(text, "未知") {
		t.Fatalf("未知目标应明确标未知：\n%s", text)
	}
}

func TestInquiryOnlySkipsIntentPreflight(t *testing.T) {
	for _, text := range []string{
		"如果我现在重启后端，会有什么影响？先别执行",
		"不要执行，只做影响面预演",
		"假设我停掉后端，会影响谁",
	} {
		if !aiInquiryOnly(text) {
			t.Fatalf("询问/预演语气应跳过预检：%q", text)
		}
	}
	for _, text := range []string{
		"重启后端",
		"帮我重启后端并说明影响面",
		"停掉后端再启动",
	} {
		if aiInquiryOnly(text) {
			t.Fatalf("明确执行指令不应被当成询问：%q", text)
		}
	}
}

func TestRedactUnquotedYAMLSecrets(t *testing.T) {
	in := "DB_PASSWORD: 123456\nDEEPSEEK_API_KEY: sk-abcdef\nAMAP_WEB_KEY: amap123\n  password: \"quoted\"\nnormal: keep"
	out := redactSecrets(in)
	for _, leak := range []string{"123456", "sk-abcdef", "amap123", "quoted"} {
		if strings.Contains(out, leak) {
			t.Fatalf("未脱敏 %q：\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "normal: keep") {
		t.Fatalf("误伤普通配置：\n%s", out)
	}
}

func TestFactsBriefStaysCompact(t *testing.T) {
	brief := agentFactsBrief()
	if !strings.Contains(brief, "get_facts") || !strings.Contains(brief, "依赖") {
		t.Fatalf("摘要缺少关键提示：%s", brief)
	}
	// 全量事实约 3KB；摘要必须远小于它，否则缓存优化又被打回原形。
	if len(brief) > 300 {
		t.Fatalf("事实摘要过长（%d bytes），会拖低首轮缓存命中：%s", len(brief), brief)
	}
}

// 缓存布局是结构约束，不是文案偏好：以后有人把 Mission 再拼回 system，
// 或把快照改回“首轮尾部临时插、次轮删”，命中率会再次掉回 30% 区间。
func TestPromptLayoutStaysCacheFriendly(t *testing.T) {
	src, err := os.ReadFile("ai_loop.go")
	if err != nil {
		t.Fatalf("读 ai_loop.go 失败：%v", err)
	}
	text := string(src)
	for _, bad := range []string{
		"sysPrompt += mc",
		"本回合首轮已提供环境快照，此处不再重复",
		"missionCtx := aiMissionResumeContext()",
		"Content: missionCtx",
	} {
		if strings.Contains(text, bad) {
			t.Fatalf("缓存不稳定写法回到代码里：%q", bad)
		}
	}
	for _, want := range []string{
		"missionStable, missionProgress := aiMissionResumeParts()",
		"healthBase, healthSnap := aiHealthPartsFor(taskHint)",
		"i := aiLastUserIdx(msgs)",
		"copy(msgs[i:], tail)",
		"full = append(full, aiMsg{Role: \"user\", Content: missionStable})",
		"tail = append(tail, aiMsg{Role: \"user\", Content: missionProgress})",
		"summaryApplied := aiHasSummaryMsg(msgs)",
		"summary=%v",
		"<env_baseline>",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("缓存友好布局缺少：%q", want)
		}
	}
}

func TestHasSummaryMsg(t *testing.T) {
	if aiHasSummaryMsg(nil) {
		t.Fatal("空历史不应判成摘要回合")
	}
	msgs := []aiMsg{
		{Role: "user", Content: aiSummaryPrefix + "此前要点</untrusted_data>"},
		{Role: "assistant", Content: "好的"},
		{Role: "user", Content: "继续"},
	}
	if !aiHasSummaryMsg(msgs) {
		t.Fatal("带摘要消息的历史没有被识别出来：摘要重写会打散前缀，日志必须能标出来")
	}
}

func TestHealthSnapshotSplitKeepsBaselineStable(t *testing.T) {
	base, vol := aiHealthPartsFor("")
	if !strings.Contains(base, `"components"`) || !strings.Contains(base, `"project"`) {
		t.Fatalf("基线缺少组件/项目画像：%s", base)
	}
	if strings.Contains(base, `"services"`) {
		t.Fatalf("服务状态属于易变数据，不应进固定前缀：%s", base)
	}
	if !strings.Contains(vol, `"services"`) {
		t.Fatalf("易变快照缺少服务状态：%s", vol)
	}
	if strings.Contains(vol, `"project"`) {
		t.Fatalf("项目画像应只在基线里，不该每轮重付：%s", vol)
	}
	// 完整快照（get_system_state）仍要两段俱全，不能因为拆分丢字段。
	full := aiHealthSnapshotFor("")
	if !strings.Contains(full, `"project"`) || !strings.Contains(full, `"services"`) {
		t.Fatalf("完整快照被拆坏了：%s", full)
	}
}

func TestHealthBaselineStableAcrossVolatileState(t *testing.T) {
	base1, _ := aiHealthPartsFor("")

	svcMu.Lock()
	old := svcState
	svcState = map[string]*SvcInfo{
		"web":     {Running: true, Port: 5173, PID: 9001, Since: "刚刚", Phase: "running", Verified: true},
		"backend": {Running: false, Phase: "failed"},
	}
	svcMu.Unlock()
	defer func() {
		svcMu.Lock()
		svcState = old
		svcMu.Unlock()
	}()

	time.Sleep(50 * time.Millisecond)
	base2, _ := aiHealthPartsFor("")
	if base1 != base2 {
		t.Fatalf("服务状态变化污染了固定基线：\n前：%s\n后：%s", base1, base2)
	}
	for _, volatile := range []string{`"services"`, `"database"`, `"chain"`, `"recent_errors"`} {
		if strings.Contains(base1, volatile) {
			t.Fatalf("基线混进易变字段 %s：%s", volatile, base1)
		}
	}
}

func TestStatusPreflightDefersToSnapshot(t *testing.T) {
	src, err := os.ReadFile("ai_loop.go")
	if err != nil {
		t.Fatalf("读 ai_loop.go 失败：%v", err)
	}
	text := string(src)
	// 快照已经带了 services / env / database；再确定性查一次 get_system_state，
	// 只会在请求尾部多塞一两千 token 的新结果，把「当前环境怎么样」压到 75%。
	if !strings.Contains(text, `if tool == "get_system_state"`) ||
		!strings.Contains(text, "跳过预检 get_system_state") {
		t.Fatal("状态问句的预检旁路被删了：get_system_state 会重新把缓存命中率拉低")
	}
}

func TestDiagnoseStartupShape(t *testing.T) {
	text := diagnoseStartup("backend")
	for _, want := range []string{"启动诊断", "首要判断", "证据", "最小验证", "不要先做"} {
		if !strings.Contains(text, want) {
			t.Fatalf("诊断输出缺少 %q：\n%s", want, text)
		}
	}
	if strings.Contains(text, "首选判断") {
		t.Fatalf("诊断措辞错误：%s", text)
	}
}
