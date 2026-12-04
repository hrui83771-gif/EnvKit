package main

// 桌宠养成（今日饭票）的服务端存储。
//
// 为什么不放 localStorage：桌面控制台和手机端是两个浏览器上下文，
// 手机通过局域网端口访问时 localStorage 完全独立，进度会各记各的。
// 所以饭票必须落在服务端，两端读同一份。
//
// 数据只有四个字段，够用且好解释：
//   Rice    累计白饭（0–riceGoal），满 20 可进化
//   Day     今天的日期字符串，跨天时 Done/Claimed 自动清空
//   Done    今天已完成（可领取）的任务 id
//   Claimed 今天已领过饭的任务 id（同一任务一天只能领一次）

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	riceGoal     = 20 // 累计多少份白饭可以进化
	ricePerDay   = 6  // 每天最多领几份
	riceStatFile = "pet-stat.json"
)

type petStat struct {
	Rice    int      `json:"rice"`
	Day     string   `json:"day"`
	Done    []string `json:"done"`
	Claimed []string `json:"claimed"`
	Evolved bool     `json:"evolved"` // 用户点过「进化」，二形态不再每次提示
}

var (
	petStatMu   sync.Mutex
	petStatData = petStat{Day: ""}
)

func petToday() string { return time.Now().Format("2006-01-02") }

func petStatPath() string { return filepath.Join(cfg.InstallDir, riceStatFile) }

func petStatLoad() {
	petStatMu.Lock()
	defer petStatMu.Unlock()
	b, err := os.ReadFile(petStatPath())
	if err != nil {
		return
	}
	var s petStat
	if json.Unmarshal(b, &s) == nil {
		if s.Done == nil {
			s.Done = []string{}
		}
		if s.Claimed == nil {
			s.Claimed = []string{}
		}
		petStatData = s
	}
}

func petStatSaveLocked() {
	b, err := json.MarshalIndent(petStatData, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(cfg.InstallDir, 0755)
	tmp := petStatPath() + ".tmp"
	if os.WriteFile(tmp, b, 0644) == nil {
		_ = os.Rename(tmp, petStatPath())
	}
}

// rollDay 跨天清零：只比日期字符串，不挂定时器。
// 桌宠可能整夜开着，所有读写入口都先过这一道。
func petStatRollDayLocked(today string) (rolled bool) {
	if petStatData.Day == today {
		return false
	}
	petStatData.Day = today
	petStatData.Done = []string{}
	petStatData.Claimed = []string{}
	return true
}

func hasID(xs []string, id string) bool {
	for _, x := range xs {
		if x == id {
			return true
		}
	}
	return false
}

func petStatViewLocked() map[string]any {
	rice := petStatData.Rice
	if rice > riceGoal {
		rice = riceGoal
	}
	credited := len(petStatData.Claimed)
	return map[string]any{
		"rice":      rice,
		"goal":      riceGoal,
		"perDay":    ricePerDay,
		"day":       petStatData.Day,
		"done":      petStatData.Done,
		"claimed":   petStatData.Claimed,
		"today":     credited,
		"evolved":   petStatData.Evolved,
		"canEvolve": rice >= riceGoal && !petStatData.Evolved,
	}
}

// handlePetStat 既是读取也是写入：POST 带上 action 才改状态。
// 只接受白名单动作，避免前端传任意 id 把进度刷满。
func handlePetStat(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		petStatMu.Lock()
		if petStatRollDayLocked(petToday()) {
			petStatSaveLocked()
		}
		v := petStatViewLocked()
		petStatMu.Unlock()
		writeJSONStatus(w, http.StatusOK, v)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Action string `json:"action"` // done | claim | evolve | reset
		ID     string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "bad json"})
		return
	}

	petStatMu.Lock()
	defer petStatMu.Unlock()
	petStatRollDayLocked(petToday())

	switch req.Action {
	case "done":
		if req.ID == "" {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "missing id"})
			return
		}
		if !hasID(petStatData.Done, req.ID) {
			petStatData.Done = append(petStatData.Done, req.ID)
			sort.Strings(petStatData.Done)
		}
	case "claim":
		// 三个前置：今天做过、今天没领过、还没到每日上限。
		if !hasID(petStatData.Done, req.ID) {
			writeJSONStatus(w, http.StatusOK, map[string]any{"error": "not done yet", "stat": petStatViewLocked()})
			return
		}
		if hasID(petStatData.Claimed, req.ID) || len(petStatData.Claimed) >= ricePerDay {
			writeJSONStatus(w, http.StatusOK, map[string]any{"error": "already claimed", "stat": petStatViewLocked()})
			return
		}
		if petStatData.Rice >= riceGoal {
			writeJSONStatus(w, http.StatusOK, map[string]any{"error": "already full", "stat": petStatViewLocked()})
			return
		}
		petStatData.Claimed = append(petStatData.Claimed, req.ID)
		sort.Strings(petStatData.Claimed)
		petStatData.Rice++
	case "evolve":
		if petStatData.Rice < riceGoal {
			writeJSONStatus(w, http.StatusOK, map[string]any{"error": "not enough rice", "stat": petStatViewLocked()})
			return
		}
		petStatData.Evolved = true
	case "reset":
		// 只在开发调试时用得上；也给了「我不想要了」一个出口。
		petStatData = petStat{Day: petToday(), Done: []string{}, Claimed: []string{}}
	default:
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "unknown action"})
		return
	}
	petStatSaveLocked()
	writeJSONStatus(w, http.StatusOK, petStatViewLocked())
}
