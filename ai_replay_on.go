package main

// ai_replay_on.go —— 「当前是不是在按录像回放」的唯一判据。
//
// 调用方用它判断「能不能再多要一次上游响应」：回放是**冻结的往返序列**，
// 多要一次必然撞上「回放已用完」，把一条本来通过的回归用例变成报错。
//
// 实测 2026-11-30：结构块补写（ai_loop.go 的 blockRetried）加进来之后，
// `TestReplayDrivesLoopAndTrace` / `TestIncidentGate` 全红在「回放已用完」，
// 而产品行为本身是对的 —— 缺的是这个判据。
//
// 只读环境变量、无状态，放在单独文件里，避免和回放状态机（ai_replay.go）
// 的读写路径混在一起。

import (
	"os"
	"strings"
)

func aiReplayOn() bool {
	return strings.TrimSpace(os.Getenv("ENVKIT_AI_REPLAY")) != ""
}
