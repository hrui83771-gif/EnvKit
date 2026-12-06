package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 玩耍模式 P0 的三条验收：work 前缀逐字节不变、play = work + 语气 + 状态、
// 两种模式的工具清单完全一致。任何一条破了，这个功能都会伤到本来的工作流。

func TestPetToneWorkPrefixUnchanged(t *testing.T) {
	withPetCfg(t, PetConfig{})
	if got := petAIMode(); got != "work" {
		t.Fatalf("空配置应落到 work，得到 %q", got)
	}

	// 普通轮：必须和 v3.9 的拼接结果逐字节相同，否则全量用户的缓存被打冷
	if got, want := aiSystemPromptForTurn(false, "zh"), aiSystemPrompt+aiLangDirective("zh"); got != want {
		t.Fatalf("work 普通轮 system 变了\n got len=%d\nwant len=%d", len(got), len(want))
	}
	// 恢复轮
	wantRepair := aiSystemPrompt + "\n" + aiRepairDirective + aiLangDirective("en")
	if got := aiSystemPromptForTurn(true, "en"); got != wantRepair {
		t.Fatalf("work 恢复轮 system 变了\n got len=%d\nwant len=%d", len(got), len(wantRepair))
	}
	// 老配置里 mode 写成别的值，也不能自己变成玩耍语气
	withPetCfg(t, PetConfig{Mode: "PLAY?"})
	if got := petAIMode(); got != "work" {
		t.Fatalf("非法 mode 应回退 work，得到 %q", got)
	}
}

func TestPetTonePlayAppends(t *testing.T) {
	withPetCfg(t, PetConfig{Mode: "play"})
	if got := petAIMode(); got != "play" {
		t.Fatalf("play 没生效，得到 %q", got)
	}

	got := aiSystemPromptForTurn(false, "zh")
	if !strings.HasPrefix(got, aiSystemPrompt) {
		t.Fatal("play 模式必须复用同一段基础提示做前缀")
	}
	if !strings.Contains(got, aiPetPlayTone) {
		t.Fatal("play 模式缺语气层")
	}
	if !strings.Contains(got, "<pet_state>") {
		t.Fatal("play 模式缺白饭状态")
	}
	// 状态块必须在语言指令之前：英文指令是靠后的强约束
	en := aiSystemPromptForTurn(false, "en")
	if i, j := strings.Index(en, "<pet_state>"), strings.Index(en, "IMPORTANT — LANGUAGE"); i < 0 || j < 0 || i > j {
		t.Fatalf("状态块应位于语言指令之前（state=%d lang=%d）", i, j)
	}
	// 恢复轮也要带上语气，否则出错重试时突然变回正经人
	if !strings.Contains(aiSystemPromptForTurn(true, "zh"), aiPetPlayTone) {
		t.Fatal("恢复轮丢了语气层")
	}
}

// TestPetPersonaLayer：人设层（L2）必须紧跟语气层，且 work 模式一个字节都不带。
//
// 为什么要单独锁：这一段是「她知道自己是谁」的唯一来源。丢了它，语气还在、人没了 ——
// 被问「你是谁 / 长什么样 / 为什么叫大肥鱼」时会退回「我是一个 AI 助手」。
func TestPetPersonaLayer(t *testing.T) {
	withPetCfg(t, PetConfig{Mode: "play"})
	got := aiSystemPromptForTurn(false, "zh")

	if !strings.Contains(got, aiPetPersona) {
		t.Fatal("play 模式缺人设层")
	}
	// 顺序：语气 → 人设 → 状态。人设必须在状态块之前，否则会被状态块的数字挤到末尾
	if i, j := strings.Index(got, aiPetPlayTone), strings.Index(got, aiPetPersona); i < 0 || j < 0 || i > j {
		t.Fatalf("人设层应紧跟语气层（tone=%d persona=%d）", i, j)
	}
	if k := strings.Index(got, "<pet_state>"); k < 0 || k < strings.Index(got, aiPetPersona) {
		t.Fatalf("人设层应在状态块之前（persona=%d state=%d）", strings.Index(got, aiPetPersona), k)
	}
	// 恢复轮同样带人设
	if !strings.Contains(aiSystemPromptForTurn(true, "zh"), aiPetPersona) {
		t.Fatal("恢复轮丢了人设层")
	}

	// 三条核心设定必须真的落在文本里：外号的来历、外观、养成线。
	// 不锁具体字句，只锁"这几件事有没有告诉她"。
	for _, want := range []string{"我不是大肥鱼", "鲸尾", "白饭"} {
		if !strings.Contains(aiPetPersona, want) {
			t.Fatalf("人设层缺关键设定 %q", want)
		}
	}

	// work 模式绝对不能带：全量用户的稳定前缀 + 不换人格
	withPetCfg(t, PetConfig{})
	if strings.Contains(aiSystemPromptForTurn(false, "zh"), aiPetPersona) {
		t.Fatal("work 模式不该带人设层")
	}
}

func TestPetToneToolsUnchanged(t *testing.T) {
	withPetCfg(t, PetConfig{})
	work, err1 := json.Marshal(aiToolDefsForTurn(false))
	withPetCfg(t, PetConfig{Mode: "play"})
	play, err2 := json.Marshal(aiToolDefsForTurn(false))
	if err1 != nil || err2 != nil {
		t.Fatalf("marshal: %v %v", err1, err2)
	}
	if string(work) != string(play) {
		t.Fatal("两种模式的工具清单必须完全一致：玩耍模式不拆工具、不降权限")
	}
}

func TestPetStateDirectiveNumbers(t *testing.T) {
	withPetCfg(t, PetConfig{Mode: "play"})
	petStatMu.Lock()
	old := petStatData
	petStatData = petStat{Day: petToday(), Rice: 7, Claimed: []string{"a", "b"}, Done: []string{"a", "b"}}
	petStatMu.Unlock()
	t.Cleanup(func() {
		petStatMu.Lock()
		petStatData = old
		petStatMu.Unlock()
	})

	s := petStateDirective()
	for _, want := range []string{"2/6", "7/20", "13 碗"} {
		if !strings.Contains(s, want) {
			t.Fatalf("状态块缺 %q：\n%s", want, s)
		}
	}
	if !strings.Contains(s, "不许催饭") {
		t.Fatal("状态块必须写明不许催饭，否则她会退化成要饭机器")
	}
}

func TestPetConfigModeAPI(t *testing.T) {
	withPetCfg(t, PetConfig{})

	// GET 空值回显 work
	rec := httptest.NewRecorder()
	handlePetConfig(rec, httptest.NewRequest(http.MethodGet, "/api/pet/config", nil))
	var pc PetConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &pc); err != nil {
		t.Fatalf("GET 不是 JSON：%v", err)
	}
	if pc.Mode != "work" {
		t.Fatalf("空配置应回显 work，得到 %q", pc.Mode)
	}

	// 切到 play
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/pet/config", strings.NewReader(`{"mode":"play"}`))
	handlePetConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("切 play 失败：%d %s", rec.Code, rec.Body.String())
	}
	if got := petAIMode(); got != "play" {
		t.Fatalf("切完再读不是 play：%q", got)
	}

	// 非法值必须 400，且不能把已有值改坏
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/pet/config", strings.NewReader(`{"mode":"boss"}`))
	handlePetConfig(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 mode 应 400，得到 %d", rec.Code)
	}
	if got := petAIMode(); got != "play" {
		t.Fatalf("非法请求把已有模式改坏了：%q", got)
	}

	// 只改天气不能把模式冲掉（*string 合并语义）
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/pet/config", strings.NewReader(`{"weather_city":"合肥"}`))
	handlePetConfig(rec, req)
	if got := petAIMode(); got != "play" {
		t.Fatalf("改天气把语气模式冲掉了：%q", got)
	}
}

// TestPetPlayTemperature 玩耍模式给一点额外发散，但必须封顶、且不能盖掉显式覆盖。
//
// 为什么这条要单独锁：temperature 同时管工具参数生成。抬太高，路径会拼错、
// JSON 会多一个逗号——那类错误在真机上表现为"命令跑歪了"，比语气平淡糟得多。
func TestPetPlayTemperature(t *testing.T) {
	withPetCfg(t, PetConfig{})
	oldAI := cfg.AI
	cfg.AI = &AIConfig{Temperature: 0.6}
	t.Cleanup(func() { cfg.AI = oldAI })

	temp := func(override float64) float64 {
		t.Helper()
		p := aiPayload(nil, nil, AIQuirk{}, override, false)
		v, ok := p["temperature"].(float64)
		if !ok {
			t.Fatalf("temperature 不是 float64：%#v", p["temperature"])
		}
		return v
	}

	if got := temp(-1); got != 0.6 {
		t.Fatalf("work 模式温度被改动：%v（应为 0.6，逐字节不变）", got)
	}
	cfg.Pet.Mode = "play"
	if got := temp(-1); got != 0.75 {
		t.Fatalf("play 模式应为 0.75（0.6+0.15 且封顶），实得 %v", got)
	}
	// 用户自己调得很高时不许再往上抬
	cfg.AI.Temperature = 0.9
	if got := temp(-1); got != 0.9 {
		t.Fatalf("play 不该把 0.9 继续往上抬，实得 %v", got)
	}
	// 调用方显式指定的温度优先级最高（杂活模型、测试都靠它）
	cfg.AI.Temperature = 0.6
	if got := temp(0.2); got != 0.2 {
		t.Fatalf("显式 tempOverride 被模式加成吞掉了：%v", got)
	}
	// 上游拒 temperature 的模型（TempMode=one）仍然走 1.0，不受模式影响
	p := aiPayload(nil, nil, AIQuirk{TempMode: "one"}, -1, false)
	if v, _ := p["temperature"].(float64); v != 1.0 {
		t.Fatalf("TempMode=one 的模型应发 1.0，实得 %#v", p["temperature"])
	}
}

// TestTimeAnchors 「现在」只有一个来源，两处提示都必须带它。
//
// 实测（2026-12-02）：快照里链端 at=23:19:52 是上一次检测的时刻（缓存值），
// 模型把它当成了现在，把 20:31 说成「23 点多了」。时间不能塞进 L0（共享前缀，
// 每轮变一次就把所有用户缓存打冷），只能挂在两处易变快照上。
func TestTimeAnchors(t *testing.T) {
	withPetCfg(t, PetConfig{Mode: "play"})
	now := time.Now().Format("2006-01-02 15:04")

	// 环境快照前言：work 与 play 共用，必须带当前时间，且前缀不能变
	//（ai_body_test 靠这个前缀识别"这是系统注入的快照"）
	n := envStateNotice()
	if !strings.HasPrefix(n, "（系统注入的当前环境快照") {
		t.Fatalf("env_state 前言前缀变了，会漏判快照消息：%q", n[:40])
	}
	if !strings.Contains(n, now) {
		t.Fatalf("env_state 前言缺当前时间 %s：%q", now, n)
	}
	if !strings.Contains(n, "不是现在") {
		t.Fatalf("env_state 前言没说明 at 不是现在：%q", n)
	}

	// pet_state：**不许**再带时间戳。
	//
	// v5.6 之前这里要求"必须带当前时间"，理由是"唯一可信的现在"。实测证明这个位置
	// 是错的：pet_state 拼在 system 里，system 后面紧跟整段历史，时间每跨一分钟一变，
	// 就从这里把整段历史的前缀缓存打断（play 的 Q2 命中率 46%，同期 work 95%）。
	// 时间由 envStateNotice 提供（在 messages 里，每轮都在 user 之前），这里反向锁住，
	// 防止有人再加回来。
	st := petStateDirective()
	if strings.Contains(st, time.Now().Format("2006-01-02")) {
		t.Fatalf("pet_state 里出现了日期时间戳，会把 system 之后的整段历史缓存打冷：%q", st)
	}
}

// TestPetToneAnchorAfterSwitch：切换实时性靠"尾部锚"补位。
//
// 实测（2026-12-06）：切 play 后 system 立刻换了，但回答仍沿用历史里的正经口吻
//（"那就先不干。不想动的时候硬坐一小时…"，几乎没嘴）；切回 work 后第一句还在
// 提白饭——而 work 的 system 里没有 <pet_state>，那句话只能来自历史。前端的
// aiToneIntro 也只救回一个自称。
//
// 三条锁：
//  1. 没切换过（常态）一个锚都不许插 —— work 的"零追加"不能被这个功能破掉；
//  2. 切换后前 3 个新回合各插一次，方向跟着当前模式走；
//  3. 第 4 次起自动停 —— 常驻锚等于每轮多付消息，且会把"上面是旧格式"念第三遍。
func TestPetToneAnchorAfterSwitch(t *testing.T) {
	atomic.StoreInt32(&petToneAnchorLeft, 0)

	// 1. 常态：work 与 play 都不插
	for _, m := range []string{"work", "play"} {
		withPetCfg(t, PetConfig{Mode: m})
		if got := petToneAnchor(); got != "" {
			t.Fatalf("%s 常态不该插锚，得到 %q", m, got)
		}
	}

	// 2. 切到 play：三次都是玩耍示范，且必须给可照抄的台词（不给否定句）
	withPetCfg(t, PetConfig{Mode: "play"})
	petToneSwitchReset()
	for i := 0; i < 3; i++ {
		got := petToneAnchor()
		if !strings.Contains(got, "玩耍语气") {
			t.Fatalf("第 %d 个锚没指向玩耍：%q", i+1, got)
		}
		if !strings.Contains(got, "示范口吻") {
			t.Fatalf("第 %d 个锚没给示范台词：%q", i+1, got)
		}
	}

	// 3. 第四次起必须停
	if got := petToneAnchor(); got != "" {
		t.Fatalf("额度用完后还在插锚：%q", got)
	}

	// 4. 切回 work：锚必须给工程口吻的示范
	withPetCfg(t, PetConfig{Mode: "work"})
	petToneSwitchReset()
	got := petToneAnchor()
	if !strings.Contains(got, "工作语气") || !strings.Contains(got, "结论") {
		t.Fatalf("work 锚没给工程口吻示范：%q", got)
	}
	// 复位，避免影响同包其它测试
	atomic.StoreInt32(&petToneAnchorLeft, 0)
}
