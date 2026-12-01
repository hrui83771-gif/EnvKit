#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""accept.py —— 一键验收（3.11）：把收口要跑的三道闸串成一条命令。

    python tools/accept.py            # go test 全量 + 判据自检 + 评测门禁
    python tools/accept.py --build    # 先按规范重建两个 exe，再跑三道闸
    python tools/accept.py --skip-go  # 只跑判据自检 + 门禁（改 Python 装置后快速复核）

## 为什么需要它

3.10 收口时这三步是手工依次跑的，漏跑任何一步都可能让"看起来绿了"
的提交带着红进门：go test 管产品代码、recovery_selftest 管判据装置
（四表一致性）、eval_gate 管评测数据对冻结基线。三者守的是不同的东西，
缺一不可。串成一条命令并打印汇总表，收口时不必再凭记忆挨个敲。

退出码：任何一道闸失败即非零（可直接接进 CI / pre-commit）。
"""
import argparse
import os
import subprocess
import sys
import time
from pathlib import Path

try:
    sys.stdout.reconfigure(encoding='utf-8')
except Exception:
    pass

ROOT = Path(__file__).resolve().parent.parent
GO = Path(r"C:\EnvKit\tools\go\bin\go.exe")
GOTMP = ROOT / ".gotmp"


def go_env():
    if not GO.exists():
        sys.exit(f"[FATAL] 找不到管理版 Go：{GO}\n"
                 f"        PATH 里的系统 Go 版本太旧，会造出编译失败式假红。")
    e = os.environ.copy()
    e.update({
        "GOROOT": str(GO.parent.parent),
        "GOTOOLCHAIN": "local",
        "GOPROXY": "off",
        "GOTMPDIR": str(GOTMP),
        "PYTHONUTF8": "1",
        # 子步骤（eval_gate）里是裸 'go' 调用，PATH 不解掉就会落到系统旧 Go，
        # go.mod 版本要求对不上，报出来的是"编译失败"而不是"哪条检查红了"。
        "PATH": str(GO.parent) + os.pathsep + e.get("PATH", ""),
    })
    return e


def run(cmd, env=None, timeout=600):
    t0 = time.time()
    r = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True,
                       text=True, encoding="utf-8", errors="replace", timeout=timeout)
    return r.returncode, (r.stdout or "") + (r.stderr or ""), time.time() - t0


def tail(s, n=1200):
    return s[-n:] if len(s) > n else s


def main():
    ap = argparse.ArgumentParser(description="一键验收：go test + 判据自检 + 评测门禁")
    ap.add_argument("--build", action="store_true", help="先按规范重建 EnvKit.exe / EnvKit_ab.exe")
    ap.add_argument("--skip-go", action="store_true", help="跳过 go test（只复核 Python 装置与门禁）")
    a = ap.parse_args()

    GOTMP.mkdir(exist_ok=True)
    steps = []   # (name, ok, seconds, output_tail)

    if a.build:
        for exe in ("EnvKit.exe", "EnvKit_ab.exe"):
            rc, out, dt = run([str(GO), "build", "-trimpath", "-ldflags", "-s -w",
                               "-o", exe, "."], env=go_env(), timeout=300)
            steps.append((f"build {exe}", rc == 0, dt, tail(out)))
            print(f"[{'OK' if rc == 0 else 'FAIL'}] build {exe}  {dt:.1f}s")
            if rc != 0:
                print(tail(out))
                return summarize(steps)

    if not a.skip_go:
        rc, out, dt = run([str(GO), "test", "-count=1", "-timeout", "5m", "."],
                          env=go_env(), timeout=600)
        steps.append(("go test", rc == 0, dt, tail(out)))
        print(f"[{'OK' if rc == 0 else 'FAIL'}] go test 全量  {dt:.1f}s")
        if rc != 0:
            print(tail(out, 2000))

    rc, out, dt = run([sys.executable, str(ROOT / "tools" / "recovery_selftest.py")])
    ok = rc == 0 and "全部通过" in out
    steps.append(("recovery_selftest", ok, dt, tail(out)))
    last = [ln for ln in out.splitlines() if ln.strip()][-1:] 
    print(f"[{'OK' if ok else 'FAIL'}] 判据自检  {dt:.1f}s  {last[0] if last else ''}")
    if not ok:
        print(tail(out, 1500))

    rc, out, dt = run([sys.executable, str(ROOT / "tools" / "eval_gate.py")],
                      env=go_env())
    steps.append(("eval_gate", rc == 0, dt, tail(out)))
    print(f"[{'OK' if rc == 0 else 'FAIL'}] 评测门禁  {dt:.1f}s")
    if rc != 0:
        print(tail(out, 1500))

    return summarize(steps)


def summarize(steps):
    print("\n" + "=" * 56)
    print("验收汇总")
    print("=" * 56)
    failed = 0
    for name, ok, dt, _ in steps:
        print(f"  {'✓' if ok else '✗'} {name:<24} {dt:6.1f}s")
        if not ok:
            failed += 1
    if failed:
        print(f"\n验收未通过：{failed} 道闸失败。")
        return 1
    print("\n验收通过：三道闸全绿。")
    return 0


if __name__ == "__main__":
    sys.exit(main())