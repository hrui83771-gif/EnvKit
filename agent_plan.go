package main

// agent_plan.go —— ActionPlan：把“模型脑子里的步骤”变成可检查的执行契约
//
// 这不是审批流。用户不需要点“批准计划”，计划也不会阻塞执行。
// 它只解决一个结构问题：在此之前，Agent 只有**事后**的 planTrack（工具调用完
// 才记一笔），没有任何“动手前承诺要做什么”的对象。于是：
//
//   - 五个调用各自合法，合起来可能不合法（停库 → 备份失败 → 后端留在停止态）；
//   - 中途失败后，系统只知道“某工具失败了”，不知道它原本属于哪一步；
//   - Mission 续作只能回放“已完成步骤”，没有未来计划可继续。
//
// 本文件的最小实现：
//  1. `propose_plan` 工具让模型在动手前登记目标、步骤、预期证据；
//  2. 每个工具调用与计划匹配，计划外写操作记 deviation（可见、可审计，但不阻断）；
//  3. 计划随 Mission 持久化，续作时把“还没做的步骤”一起注入。
//
// 刻意不做：计划审批、计划强制阻断、多方案投票。它们会把简单任务变重，
// 与 EnvKit “用户始终能手动驾驶”的定位冲突。

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// AgentPlanStep 计划中的一步。Status 取值：
//
//	pending / in_progress / done / failed / skipped
type AgentPlanStep struct {
	Seq              int      `json:"seq"`
	Tool             string   `json:"tool"`
	Target           string   `json:"target,omitempty"`
	Why              string   `json:"why,omitempty"`
	ExpectedEvidence []string `json:"expected_evidence,omitempty"`
	Status           string   `json:"status"`
	Evidence         string   `json:"evidence,omitempty"`
	CauseLayer       string   `json:"cause_layer,omitempty"`
}

// AgentPlanDeviation 计划外写操作。**记录但不阻断**：
// 模型可以因为现场变化临时改道，系统需要知道“它改道了”，而不是假装没发生。
type AgentPlanDeviation struct {
	Seq    int    `json:"seq"`
	Tool   string `json:"tool"`
	Target string `json:"target,omitempty"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at"`
}

// AgentPlanRecord 一次任务的动作契约。
type AgentPlanRecord struct {
	Goal       string               `json:"goal"`
	Steps      []AgentPlanStep      `json:"steps"`
	Deviations []AgentPlanDeviation `json:"deviations,omitempty"`
	CreatedAt  string               `json:"created_at"`
	UpdatedAt  string               `json:"updated_at"`
}

// 单执行体：EnvKit 的 AI 回合本来就被 aiChatMu 串行化，这里沿用同一口径。
// 不把 pointer 传进每个工具闭包，是为了不让全部工具签名改一遍；
// 代价是测试必须显式 bind/clear，已在单测里覆盖。
var (
	agentPlanMu  sync.Mutex
	agentPlanCur *AgentPlanRecord
)

func aiAgentPlanBind(p *AgentPlanRecord) func() {
	agentPlanMu.Lock()
	prev := agentPlanCur
	agentPlanCur = p
	agentPlanMu.Unlock()
	return func() {
		agentPlanMu.Lock()
		agentPlanCur = prev
		agentPlanMu.Unlock()
	}
}

func aiAgentPlanDeclare(goal string, steps []AgentPlanStep) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return "", fmt.Errorf("计划缺少目标")
	}
	if len(steps) == 0 {
		return "", fmt.Errorf("计划至少要有一步")
	}
	if len(steps) > 20 {
		return "", fmt.Errorf("计划最多 20 步（当前 %d 步），请先聚焦当前目标", len(steps))
	}
	for i := range steps {
		steps[i].Seq = i + 1
		if steps[i].Status == "" {
			steps[i].Status = "pending"
		}
		if steps[i].Tool == "propose_plan" {
			return "", fmt.Errorf("计划步骤不能是 propose_plan 本身")
		}
		if _, ok := aiToolRegistry[steps[i].Tool]; !ok {
			return "", fmt.Errorf("计划第 %d 步使用了不存在的工具 %q", i+1, steps[i].Tool)
		}
	}

	agentPlanMu.Lock()
	if agentPlanCur == nil {
		agentPlanMu.Unlock()
		return "", fmt.Errorf("当前不在 AI 回合内，无法登记计划")
	}
	// 已经执行过任何一步就不许整张替换：那会让“已完成步骤”失去归属。
	// 还没动手时允许改计划，这是正常的“想清楚再改”。
	for _, s := range agentPlanCur.Steps {
		if s.Status == "done" || s.Status == "failed" || s.Status == "in_progress" {
			agentPlanMu.Unlock()
			return "", fmt.Errorf("计划已开始执行，不能整张替换；请继续当前计划，或在偏离时说明原因")
		}
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	agentPlanCur.Goal = goal
	agentPlanCur.Steps = steps
	agentPlanCur.Deviations = nil
	agentPlanCur.CreatedAt = now
	agentPlanCur.UpdatedAt = now
	rec := *agentPlanCur
	rec.Steps = append([]AgentPlanStep(nil), steps...)
	agentPlanMu.Unlock()
	// 计划一登记就落盘，避免第一歩前断流导致“目标还在、计划没了”。
	aiMissionPlanSet(&rec)

	var b strings.Builder
	b.WriteString("已登记执行计划（不是审批，写操作仍会弹确认）：\n")
	for _, s := range steps {
		b.WriteString(fmt.Sprintf("%d. %s", s.Seq, s.Tool))
		if s.Target != "" {
			b.WriteString("(" + s.Target + ")")
		}
		if s.Why != "" {
			b.WriteString(" —— " + s.Why)
		}
		if len(s.ExpectedEvidence) > 0 {
			b.WriteString("\n   预期证据：" + strings.Join(s.ExpectedEvidence, "、"))
		}
		b.WriteString("\n")
	}
	b.WriteString("接下来按此计划执行；现场变化可以偏离，但计划外写操作会被记录为 deviation。")
	return strings.TrimRight(b.String(), "\n"), nil
}

// aiAgentPlanObserve 在工具执行前匹配计划。只把**写操作**的计划外调用记成偏离；
// 只读探索本来就允许临时发生，否则模型会被计划绑死、反而不会查证。
func aiAgentPlanObserve(tool, target string, write bool) {
	if tool == "propose_plan" {
		return
	}
	agentPlanMu.Lock()
	defer agentPlanMu.Unlock()
	p := agentPlanCur
	if p == nil || len(p.Steps) == 0 {
		return
	}
	for i := range p.Steps {
		s := &p.Steps[i]
		if s.Status != "pending" && s.Status != "in_progress" {
			continue
		}
		if s.Tool != tool {
			continue
		}
		if s.Target != "" && target != "" && s.Target != target {
			continue
		}
		if s.Status == "pending" {
			s.Status = "in_progress"
			p.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
		}
		return
	}
	if !write {
		return
	}
	// 同一工具+目标只记一次，避免确认重试把 deviations 刷爆。
	for _, d := range p.Deviations {
		if d.Tool == tool && d.Target == target {
			return
		}
	}
	p.Deviations = append(p.Deviations, AgentPlanDeviation{
		Seq:    len(p.Deviations) + 1,
		Tool:   tool,
		Target: target,
		Reason: "写操作不在已登记计划内",
		At:     time.Now().Format("2006-01-02 15:04:05"),
	})
	p.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
}

// aiAgentPlanResult 工具执行后落结果。计划步骤的成败仍以工具/复验结果为准，
// 不由模型自述。
func aiAgentPlanResult(tool, target string, ok bool, evidence, causeLayer string) {
	if tool == "propose_plan" {
		return
	}
	agentPlanMu.Lock()
	defer agentPlanMu.Unlock()
	p := agentPlanCur
	if p == nil || len(p.Steps) == 0 {
		return
	}
	for i := range p.Steps {
		s := &p.Steps[i]
		if s.Tool != tool {
			continue
		}
		if s.Target != "" && target != "" && s.Target != target {
			continue
		}
		if s.Status != "in_progress" && s.Status != "pending" {
			continue
		}
		if ok {
			s.Status = "done"
		} else {
			s.Status = "failed"
			s.CauseLayer = causeLayer
		}
		s.Evidence = firstLines(strings.TrimSpace(evidence), 300)
		p.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
		return
	}
}

// aiAgentPlanSnapshot 返回一份拷贝，供 Mission 落盘 / UI 展示。
func aiAgentPlanSnapshot() *AgentPlanRecord {
	agentPlanMu.Lock()
	defer agentPlanMu.Unlock()
	if agentPlanCur == nil || len(agentPlanCur.Steps) == 0 {
		return nil
	}
	cp := *agentPlanCur
	cp.Steps = append([]AgentPlanStep(nil), agentPlanCur.Steps...)
	cp.Deviations = append([]AgentPlanDeviation(nil), agentPlanCur.Deviations...)
	return &cp
}

// aiAgentPlanPrompt 给续作上下文的渲染。**未完成步骤要一起给**：
// 只回放已完成步骤，模型会重新规划一遍，续作就退化成“从头再来”。
func aiAgentPlanPrompt(p *AgentPlanRecord) string {
	if p == nil || len(p.Steps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("本行动的既定计划（执行契约，不是审批）：\n")
	for _, s := range p.Steps {
		mark := "待执行"
		switch s.Status {
		case "done":
			mark = "完成"
		case "failed":
			mark = "失败"
		case "in_progress":
			mark = "执行中"
		case "skipped":
			mark = "跳过"
		}
		b.WriteString(fmt.Sprintf("%d. [%s] %s", s.Seq, mark, s.Tool))
		if s.Target != "" {
			b.WriteString("(" + s.Target + ")")
		}
		if s.Why != "" {
			b.WriteString(" —— " + s.Why)
		}
		if len(s.ExpectedEvidence) > 0 {
			b.WriteString(" · 预期证据：" + strings.Join(s.ExpectedEvidence, "、"))
		}
		if s.CauseLayer != "" {
			b.WriteString(" · 归因层：" + s.CauseLayer)
		}
		if s.Evidence != "" {
			b.WriteString(" · 结果：" + firstLines(s.Evidence, 160))
		}
		b.WriteString("\n")
	}
	if len(p.Deviations) > 0 {
		b.WriteString("计划外写操作（已记录，不代表授权）：\n")
		for _, d := range p.Deviations {
			b.WriteString(fmt.Sprintf("- %s(%s)：%s\n", d.Tool, d.Target, d.Reason))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func init() {
	aiToolRegistry["propose_plan"] = aiTool{
		Desc: "在动手前登记本次任务的执行计划。多步任务、或包含写操作的任务应先调用它；" +
			"一步任务不必调用。计划不是审批：不会打断用户，写操作仍会弹确认。" +
			"每步写清工具、目标、为什么做、预期证据；执行中可偏离，但计划外写操作会被记录为 deviation。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"goal": map[string]any{"type": "string", "description": "这次要达成的目标，一句话"},
			"steps": map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": 20,
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"tool":   map[string]any{"type": "string", "description": "要调用的工具名"},
						"target": map[string]any{"type": "string", "description": "目标，如 backend / web / 表名"},
						"why":    map[string]any{"type": "string", "description": "为什么做这一步"},
						"expected_evidence": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"description": "做完后拿什么客观证据判断这一步成功",
						},
					},
					"required": []string{"tool"},
				},
			},
		}, "required": []string{"goal", "steps"}},
		Execute: func(args map[string]any) (string, error) {
			goal, _ := args["goal"].(string)
			rawSteps, _ := args["steps"].([]any)
			steps := make([]AgentPlanStep, 0, len(rawSteps))
			for _, raw := range rawSteps {
				m, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				step := AgentPlanStep{}
				step.Tool, _ = m["tool"].(string)
				step.Target, _ = m["target"].(string)
				step.Why, _ = m["why"].(string)
				if ev, ok := m["expected_evidence"].([]any); ok {
					for _, e := range ev {
						if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
							step.ExpectedEvidence = append(step.ExpectedEvidence, s)
						}
					}
				}
				steps = append(steps, step)
			}
			return aiAgentPlanDeclare(goal, steps)
		},
	}
}
