package main

// agent_facts.go —— Agent 的事实账本（Harness 第一层）
//
// 目的不是再做一个状态接口，而是把"环境里什么是真的"从**平铺快照**升级为
// **带出处的事实**：
//
//	key / value / source / observed_at / ttl / confidence / evidence
//
// 为什么需要它：
//  1. 快照只告诉模型"现在是什么"，不告诉它"这条是配置写的、探测到的、还是推断的"；
//     模型无法区分 `port=8080` 来自 config 还是 probe，出错时也不知道该重读配置还是重探端口。
//  2. 事实过期后应触发重采，而不是每轮重新探索。TTL 是这一步的最小实现。
//  3. 服务依赖（Service.DependsOn）已经在 topology.go 里，但没暴露给 Agent；
//     没有依赖图，模型无法判断"停 MySQL 会不会把 backend 带崩"。
//
// 当前刻意**不做持久化**：事实由 Runtime 现场构建，source/observed_at 已经足够
// 让模型和审计区分"读到什么"与"推出什么"。等真的需要跨重启记忆时，再把
// FactStore 落到磁盘；先做最小闭环，避免又造一个会和 Runtime 分叉的事实源。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// AgentFact 一条可被 Agent 引用的事实。
//
// Source 取值：
//
//	config   配置里写死的（用户意图/声明）
//	runtime  Runtime 当前状态（进程/端口/健康）
//	probe    探针实测（组件版本、链端端口）
//	verify   复验结论（端口/HTTP/备份/共识）
//	inferred 规则推断（启动脚本、项目类型）
//
// 注意：`source=config` 不等于"事实正确"，只等于"这是用户声明的"。
// 模型必须能看见这个区别，才会在配置与实测冲突时选择复验而不是站队。
type AgentFact struct {
	Key        string   `json:"key"`
	Value      any      `json:"value"`
	Source     string   `json:"source"`
	ObservedAt string   `json:"observed_at,omitempty"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
	Stale      bool     `json:"stale,omitempty"`
	Confidence float64  `json:"confidence,omitempty"`
	Evidence   []string `json:"evidence,omitempty"`
}

// factTTL 是事实的默认新鲜度。runtime 状态变化快，给 15 秒；
// 组件版本/项目画像变化慢，给 5 分钟；配置事实不设 TTL（用户改配置会走
// configwatch 热重载，届时整张表重建）。
const (
	factTTLRuntime = 15 * time.Second
	factTTLProbe   = 5 * time.Minute
	factTTLInfer   = 5 * time.Minute
)

// agentFacts 构建当前事实账本。调用方拿到的是一份快照，不共享内部状态。
//
// 顺序按 key 排序：工具清单/事实列表的顺序稳定，才不会让上游前缀缓存
// 因为 Go map 随机遍历而每轮失效。
func agentFacts() []AgentFact {
	now := time.Now()
	out := make([]AgentFact, 0, 64)
	seen := map[string]bool{}

	add := func(key string, value any, source string, observed time.Time, ttl time.Duration, conf float64, evidence ...string) {
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		f := AgentFact{
			Key:        key,
			Value:      value,
			Source:     source,
			Confidence: conf,
			Evidence:   nonEmpty(evidence),
		}
		if !observed.IsZero() {
			f.ObservedAt = observed.Format("2006-01-02 15:04:05")
		}
		if ttl > 0 {
			f.TTLSeconds = int(ttl.Seconds())
			f.Stale = now.Sub(observed) > ttl
		}
		out = append(out, f)
	}
	stringAt := func(s string) time.Time {
		if s == "" {
			return time.Time{}
		}
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
			return t
		}
		return time.Time{}
	}

	cfgMu.Lock()
	c := cfg
	cfgMu.Unlock()

	st := currentRuntimeState()
	if st != nil {
		rtAt := stringAt(st.ObservedAt)
		if rtAt.IsZero() {
			rtAt = now
		}
		add("runtime.phase", st.Phase, "runtime", rtAt, factTTLRuntime, 1.0)
		add("runtime.busy", st.Busy, "runtime", rtAt, factTTLRuntime, 1.0)
		add("runtime.observed_at", st.ObservedAt, "runtime", rtAt, factTTLRuntime, 1.0)
		add("env.ready", st.Env.Ready, "probe", rtAt, factTTLProbe, 1.0)
		add("env.missing", st.Env.Missing, "probe", rtAt, factTTLProbe, 1.0)
		for name, ver := range st.Env.Components {
			add("component."+name+".version", ver, "probe", rtAt, factTTLProbe, 1.0)
		}
		add("project.frontend_dir", st.Project.FrontendDir, "config", time.Time{}, 0, 1.0)
		add("project.backend_dir", st.Project.BackendDir, "config", time.Time{}, 0, 1.0)
		add("project.kinds", st.Project.Kinds, "inferred", rtAt, factTTLInfer, 0.8)
		add("project.web_script", st.Project.Web, "inferred", rtAt, factTTLInfer, 0.8,
			"来源："+nonEmptyStr(st.Project.WebSource, "unknown"))
		add("project.backend_entry", st.Project.Backend, "inferred", rtAt, factTTLInfer, 0.8)
		add("project.web_deps_installed", st.Project.WebDepsInstalled, "probe", rtAt, factTTLProbe, 1.0)
		add("db.connected", st.DB.Connected, "probe", stringAt(st.DB.At), factTTLRuntime, 1.0, st.DB.Msg)
		add("db.exists", st.DB.DBExists, "probe", stringAt(st.DB.At), factTTLRuntime, 1.0, st.DB.Msg)
		add("db.version", st.DB.Version, "probe", stringAt(st.DB.At), factTTLProbe, 1.0)
		add("db.name", c.Projects.DBName, "config", time.Time{}, 0, 1.0)
		add("db.host", fmt.Sprintf("%s:%d", c.Projects.MySQLHost, c.Projects.MySQLPort), "config", time.Time{}, 0, 1.0)
		add("chain.checked", st.Chain.Checked, "probe", stringAt(st.Chain.At), factTTLRuntime, 1.0)
		add("chain.node_alive", st.Chain.Port20200, "probe", stringAt(st.Chain.At), factTTLRuntime, 1.0)
		add("chain.webase_alive", st.Chain.Port5002, "probe", stringAt(st.Chain.At), factTTLRuntime, 1.0)
		add("chain.block", st.Chain.BlockNumber, "probe", stringAt(st.Chain.At), factTTLRuntime, 1.0)
		add("chain.tx", st.Chain.TxCount, "probe", stringAt(st.Chain.At), factTTLRuntime, 1.0)
		add("chain.guard", c.Chain.ChainGuard, "config", time.Time{}, 0, 1.0)
		add("issues.count", len(st.Issues), "runtime", rtAt, factTTLRuntime, 1.0)
		issueLines := make([]string, 0, 8)
		for _, is := range st.Issues {
			if len(issueLines) >= 8 {
				break
			}
			issueLines = append(issueLines, is.Level+"/"+is.Scope+"："+is.What)
		}
		add("issues.list", issueLines, "runtime", rtAt, factTTLRuntime, 1.0)
		missingDeps := make([]string, 0)
		for name, ok := range st.Deps {
			if !ok {
				missingDeps = append(missingDeps, name)
			}
		}
		sort.Strings(missingDeps)
		add("deps.missing", missingDeps, "probe", rtAt, factTTLProbe, 1.0)
		for name, svc := range st.Services {
			prefix := "service." + name + "."
			add(prefix+"phase", svc.Phase, "runtime", rtAt, factTTLRuntime, 1.0, svc.Evidence...)
			add(prefix+"running", svc.Running, "runtime", rtAt, factTTLRuntime, 1.0)
			add(prefix+"port", svc.Port, "runtime", rtAt, factTTLRuntime, 1.0)
			add(prefix+"verified", svc.Verified, "verify", stringAt(svc.VerifyAt), factTTLRuntime, 1.0, svc.LastVerify)
			add(prefix+"last_verify", svc.LastVerify, "verify", stringAt(svc.VerifyAt), factTTLRuntime, 1.0)
			add(prefix+"source", string(svc.Source), "runtime", rtAt, factTTLRuntime, 1.0)
			if svc.LastErrKind != "" {
				add(prefix+"last_err_kind", svc.LastErrKind, "runtime", stringAt(svc.LastErrAt), factTTLRuntime, 1.0, svc.LastErr)
			}
		}
	}

	// 拓扑事实：依赖图与风险级别不来自 Runtime，而来自配置/拓扑模型。
	// 这部分即使服务当前没有运行也要有，否则模型无法做“停 A 之前先看 B”的判断。
	svcs, _ := effectiveServices(c)
	for _, s := range svcs {
		prefix := "service." + s.ID + "."
		add(prefix+"configured", true, "config", time.Time{}, 0, 1.0)
		add(prefix+"adapter", s.Adapter, "config", time.Time{}, 0, 1.0)
		add(prefix+"risk_tier", s.RiskTier, "config", time.Time{}, 0, 1.0)
		add(prefix+"probe_kind", s.Probe.Kind, "config", time.Time{}, 0, 1.0)
		add(prefix+"depends_on", s.DependsOn, "config", time.Time{}, 0, 1.0)
		if s.Verify.Target != "" || len(s.Verify.Evidence) > 0 {
			add(prefix+"verify_evidence", s.Verify.Evidence, "config", time.Time{}, 0, 1.0)
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// agentFactLines 把事实渲染成模型可读的短行。
//
// 不用 JSON 数组：事实会跟着每一轮请求走，JSON 的括号/引号是纯开销。
// 明确标 STALE，是为了让模型知道“这条要重采”，而不是把过期值当现状。
func agentFactLines(facts []AgentFact) string {
	if len(facts) == 0 {
		return "(无事实)"
	}
	var b strings.Builder
	for _, f := range facts {
		b.WriteString("- ")
		b.WriteString(f.Key)
		b.WriteString(" = ")
		b.WriteString(factValueText(f.Value))
		b.WriteString(" · source=")
		b.WriteString(f.Source)
		if f.ObservedAt != "" {
			b.WriteString(" · observed=")
			b.WriteString(f.ObservedAt)
		}
		if f.TTLSeconds > 0 {
			b.WriteString(" · ttl=")
			b.WriteString(fmt.Sprint(f.TTLSeconds))
			b.WriteString("s")
		}
		if f.Stale {
			b.WriteString(" · STALE")
		}
		if f.Confidence > 0 && f.Confidence < 1 {
			b.WriteString(" · conf=")
			b.WriteString(fmt.Sprintf("%.2f", f.Confidence))
		}
		if len(f.Evidence) > 0 {
			b.WriteString(" · evidence=")
			b.WriteString(firstLines(strings.Join(f.Evidence, "；"), 120))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// agentFactsBrief 快照里的**压缩版**事实摘要。
//
// 为什么不全量塞进快照：事实账本全量约 3KB（≈1000 token），但它放在环境快照尾部，
// 命中不了前一轮的前缀缓存；每个新会话第一轮都要按全价付一次，直接把命中率
// 从 ~50% 拉到 ~44%。而唯一快照里没有、又真正影响决策的是 depends_on——
// 其余出处/时间/证据，需要时用 get_facts 查即可。
func agentFactsBrief() string {
	facts := agentFacts()
	var deps []string
	stale := 0
	for _, f := range facts {
		if strings.HasSuffix(f.Key, ".depends_on") {
			if vs, ok := f.Value.([]string); ok && len(vs) > 0 {
				deps = append(deps, strings.TrimSuffix(f.Key, ".depends_on")+"→"+strings.Join(vs, ","))
			}
		}
		if f.Stale {
			stale++
		}
	}
	depText := "未声明任何服务依赖"
	if len(deps) > 0 {
		depText = strings.Join(deps, "；")
	}
	return fmt.Sprintf("共 %d 条事实；依赖：%s；过期 %d 条。需要出处/时间/TTL 时调用 get_facts。",
		len(facts), depText, stale)
}

func factValueText(v any) string {
	switch x := v.(type) {
	case string:
		if x == "" {
			return "（空）"
		}
		return firstLines(x, 160)
	case []string:
		if len(x) == 0 {
			return "[]"
		}
		return strings.Join(x, ", ")
	case []any:
		b, _ := json.Marshal(x)
		return firstLines(string(b), 160)
	case nil:
		return "null"
	default:
		return fmt.Sprint(v)
	}
}

func init() {
	aiToolRegistry["get_facts"] = aiTool{
		Desc: "读取 Agent 的事实账本：每条事实都带 source（config/runtime/probe/verify/inferred）、" +
			"observed_at、ttl、confidence 与 evidence。用来回答“这个值是配置写的还是探测到的”、" +
			"“事实过期没有”、“服务之间谁依赖谁”。只读，无需确认。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "按 key 子串过滤，如 service.backend / db / depends_on；留空返回全部"},
		}, "required": []string{}},
		Execute: func(args map[string]any) (string, error) {
			q, _ := args["query"].(string)
			q = strings.TrimSpace(q)
			facts := agentFacts()
			if q != "" {
				filtered := make([]AgentFact, 0, len(facts))
				for _, f := range facts {
					if strings.Contains(f.Key, q) {
						filtered = append(filtered, f)
					}
				}
				facts = filtered
			}
			if len(facts) == 0 {
				return "（没有匹配的事实）", nil
			}
			return agentFactLines(facts), nil
		},
	}
}
