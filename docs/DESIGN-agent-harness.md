# Agent Harness 补课（v3.9.x）

这份文档记录 2026-11-25 的结构性改动。它不是“再加几个功能”，而是补齐
Agent 与执行环境之间的四个表示层。

## 背景判断

在此之前，EnvKit 的强项集中在两处：

- **受控执行**：32 个工具、四档权限、428 强制确认、只读模式、审计；
- **上下文节俭**：静态前缀、尾部快照、摘要、裁剪、缓存账目。

但 Harness 的上限不取决于“模型能安全调用工具”，而取决于三件事：

1. 环境状态是不是**有出处、可过期**的事实，而不是一坨平铺快照；
2. 行动是不是**动手前可检查的契约**，而不是事后流水；
3. “做完”是不是**目标级证据**，而不是“进程还在”。

这次补的是第 1–3 件，外加失败归因。

## 1. 事实账本

文件：`agent_facts.go`

每条事实：

```text
key / value / source / observed_at / ttl / confidence / evidence
```

`source` 明确区分：

- `config`：用户配置里写的，不代表实测为真；
- `runtime`：Runtime 当前状态；
- `probe`：探针实测；
- `verify`：复验结论；
- `inferred`：规则推断。

同时把 `service.*.depends_on` 暴露给 Agent。此前 `topology.go` 已经有依赖图，
但 Agent 只看到 `web`/`backend` 两段硬编码状态，无法判断“停 MySQL 会不会带崩后端”。

入口：

- 环境快照里的 `facts`；
- 只读工具 `get_facts(query)`。

刻意**不做持久化**：先把“出处 + 新鲜度”闭环，等真的需要跨重启记忆时再落盘，
避免造出第二个会和 Runtime 分叉的事实源。

## 2. ActionPlan 执行契约

文件：`agent_plan.go`

- `propose_plan(goal, steps[])`：多步或含写操作的任务，动手前登记；
- 每步有 `tool / target / why / expected_evidence / status / cause_layer`；
- 写操作与计划匹配；计划外写操作记 `deviation`，**记录但不阻断**；
- 计划随 Mission 落盘（`Mission.Planned`），续作时把**未完成步骤**一起注入，
  不再只回放“已完成什么”。

刻意不做：计划审批、计划强制阻断、多方案投票。它们会把简单任务变重，
与“用户始终能手动驾驶”的定位冲突。

## 3. 目标级验收

文件：`goal_verify.go`

`verify_environment` 只回答“环境恢没恢复”。`verify_goal` 回答“目标达没达成”：

- `service`：复用服务复验（端口 + 存活 + HTTP + 属主）；
- `http`：状态码 / 正文包含；只允许本机或私网地址，避免成为 SSRF 入口；
- `db_table`：表存在且行数达到下限；表名经 `quoteIdent`，会话 READ ONLY。

任何一项失败或无法执行，工具返回错误并附分项证据；不再允许拿
“后端进程在跑”冒充“毕设能演示”。

## 4. 失败归因

文件：`agent_failure.go`

失败进入 `TraceStep.CauseLayer` / `PlanStepRecord.CauseLayer`，按层分类：

```text
observation / fact / inference / decision / execution / verify
```

下一步可以让 lesson 按层召回，而不是只按工具名召回。当前还没有做
“失败 → 自动修正事实/计划”的闭环，这是后续方向。

## 明确不做

- 不做多 Agent 角色化：需要的是读/写/验的边界，不是人格拆分；
- 不做计划审批 UI：计划是契约，不是点击流；
- 不做任意 shell；
- 不把 Docker / 整机快照纳入本层。
