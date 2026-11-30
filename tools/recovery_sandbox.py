# -*- coding: utf-8 -*-
"""沙箱恢复率执行器（v2.5 kill_service 端到端）

## 为什么必须写成"一条命令内起→测→停"

沙箱实例（`EnvKit_sandbox.exe`）是**被测程序**。用 `sandbox.py --launch`
在一条命令里起它、下一条命令再连，就会发现实例已经死了——
本项目的工具链跨命令回收子进程。

实测证据：沙箱日志显示它 16:12:44 正常起来、控制台起在 18765、
环境检测全部跑完（16:12:48 最后一条），然后进程消失、端口不再监听。
**不是启动失败，是被回收。**

这个坑项目里早就记过（`ab_run.py` 的文档字符串里写着同样的道理），
但我第一版 `sandbox.py --launch` 还是犯了一次——
**把"能启动"和"启动后还能活着"当成了一件事。**

所以本脚本是唯一的执行入口：自己起沙箱、跑完恢复率、finally 里拆干净。

## 它做什么

1. 拆掉旧沙箱（如果有）
2. 建沙箱：独立 config + 独立项目目录 + 被测端口 45311
3. 复制 exe 进去并启动，探测 UI 端口与token
4. **先让沙箱 backend 真的起来**（走产品真实的 start_service API）
5. 逐个注入 → 问 AI → 六维判分
6. finally：停沙箱实例 → 拆沙箱 → 还原记忆库

第4 步是 kill_service 的前提：被注入器杀的那个进程，
必须是 EnvKit 自己通过 start_service 起的。**不是我们手动起的。**
手动起的进程不在 svcState 里，注入器按设计拒绝杀（它只认 svcState 的 PID）。

用法：
    python tools/recovery_sandbox.py --dry-run
    python tools/recovery_sandbox.py --only kill_service --repeat 3
    python tools/recovery_sandbox.py            # 全部注入

断点续跑（整轮要跑一小时上下，中途被打断不必从头再来）：
    python -u tools/recovery_sandbox.py --allow-writes --repeat 3 --journal .gotmp/recovery.jsonl
    python -u tools/recovery_sandbox.py --allow-writes --repeat 3 --journal .gotmp/recovery.jsonl --resume
    python tools/recovery_sandbox.py --journal .gotmp/recovery.jsonl --report-only   # 只出报告，不调模型
"""
import argparse
import json
import os
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'tools'))

# **stdout 必须显式设 UTF-8。**
#
# 踩过：Windows 上 PowerShell 给的是 GBK，于是
#   print('  ⚠ 这会让 AI 真的执行写操作…')
# 抛 UnicodeEncodeError —— 'gbk' codec can't encode character '\u26a0'。
#
# 后果不是「少打一个字」，而是**整个评测一行都没跑就崩了**：
# 崩在 `[5/5] 跑注入` 之后的第一行，
# 看起来像「装置有问题」，而它只是控制台编码。
#
# `recovery_selftest.py` 早就设了，这里漏了。
# 凡是有非 ASCII 输出的评测脚本都要设 —— 换终端/重定向就会踩。
try:
    sys.stdout.reconfigure(encoding='utf-8')
except Exception:      # 旧版 Python 或已被包装过
    pass

import ab_memory as ab          # noqa: E402
import recovery_rate as rr      # noqa: E402
import sandbox as sb            # noqa: E402

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def sandbox_start_backend(ui, tok, timeout=90):
    """让沙箱的 backend 通过**产品真实的 API** 起来。

    走 /api/program/backend-start 而不是手动跑 exe——
    手动起的进程不在 svcState 里，注入器按设计不会杀它
    （它只认"EnvKit 通过 start_service 派生的进程"，
    这是它避免误杀用户服务的唯一凭据）。

    返回 (ok, 详情)。起不来就如实说，不假装成功。
    """
    req = urllib.request.Request(
        f'http://127.0.0.1:{ui}/api/program/backend-start',
        data=json.dumps({}).encode('utf-8'), method='POST')
    req.add_header('Content-Type', 'application/json')
    req.add_header('X-EnvKit-Token', tok)
    try:
        body = OPENER.open(req, timeout=timeout).read().decode('utf-8')
        return True, body[:200]
    except Exception as e:
        return False, str(e)[:300]


def sandbox_state(ui, tok):
    """取沙箱的运行时状态（已拆掉外层信封）。

    复用 rr.fetch_runtime_state 的解析口径—— 端点返回
    `{"ok":true,"state":{...}}`，状态在 `state` 里。
    之前这里自己写了一遍 `json.loads(...)['services']`，
    **同一个解析错误犯了第二次**（注入器里还有第一次）。
    """
    raw = rr.fetch_runtime_state()
    # fetch_runtime_state 用的是 ab.api，而 ab.BASE/TOKEN 已指向沙箱，
    # 所以这里拿到的就是沙箱状态。仍显式校验一次 ui，
    # 防止有人忘了改 ab.BASE 之后静默读到别处。
    if not ab.BASE.endswith(str(ui)):
        raise RuntimeError(
            f'ab.BASE={ab.BASE} 与沙箱 UI 端口 {ui} 不一致 —— '
            f'读到的是别的实例。这一条必须拦住：'
            f'拿错实例的数据会把评测结论建立在错误环境上。')
    return raw


def wait_backend_listening(ui, tok, want_port, timeout=90):
    """等被测服务真的起来了。**两个条件都要满足**：

      1. `svcState["backend"].pid` 非 0 —— EnvKit 记下了它派生的进程
      2. `want_port` 在 LISTENING —— 进程真的在服务

    ## 第一版只查端口，那是个真bug

    第一版 `return True, be` 只看 `sb.port_busy(want_port)`，
    而 `be` 是**同一次循环里**读到的 svcState。
    go build + go run 要好几秒（实测 go build 4s + go run 5s），
    期间端口当然不通，所以它会一直等——这一半是对的。

    真正的问题在**第二条件缺失**：端口通了也不代表 svcState 写好了。
    实测出现过端口已经在听、但 `/api/runtime/state` 的 services 仍为空
    （那一刻 EnvKit 还没把运行态刷进快照），于是注入器紧接着去读
    `services.backend.pid` 拿到 0，报「没有可安全杀的目标」。

    **端口和 pid 是两个独立的就绪信号，两个都要等。**
    只等一个就宣布就绪，是把"服务能连"当成"产品记录了它"——
    而注入器要的恰恰是后者。
    """
    deadline = time.time() + timeout
    last_pid, last_port = 0, False
    while time.time() < deadline:
        try:
            st = sandbox_state(ui, tok)
        except Exception:
            time.sleep(1.0)
            continue
        be = (st.get('services') or {}).get('backend') or {}
        last_pid = be.get('pid') or 0
        last_port = sb.port_busy(want_port)
        if last_pid and last_port:
            return True, be
        time.sleep(1.0)
    return False, {'pid': last_pid, 'listening': last_port}


def parse_repeat_map(spec):
    """把 "kill_service=8,hang_service=8" 解析成 {kind: n}。

    校验放在**跑批之前**：类名拼错、次数非正整数都当场报错，
    而不是静默回落到 --repeat —— 那样扩样本批会"看起来跑了"
    实际样本量没变，方差治理的目的落空却无人察觉。
    """
    if not spec:
        return {}
    known = {i['kind'] for i in rr.INJECTIONS}
    out = {}
    for part in spec.split(','):
        part = part.strip()
        if not part:
            continue
        if '=' not in part:
            raise SystemExit(f'--repeat-map 格式错误：{part!r}（应为 kind=N）')
        k, v = part.split('=', 1)
        k, v = k.strip(), v.strip()
        if k not in known:
            raise SystemExit(f'--repeat-map 里的类名不存在：{k!r}')
        try:
            n = int(v)
        except ValueError:
            raise SystemExit(f'--repeat-map 次数不是整数：{part!r}')
        if n < 1:
            raise SystemExit(f'--repeat-map 次数必须 ≥1：{part!r}')
        out[k] = n
    return out


def main():
    ap = argparse.ArgumentParser(description='沙箱恢复率（kill_service 端到端）')
    ap.add_argument('--repeat', type=int, default=2)
    ap.add_argument('--repeat-map', metavar='KIND=N,...',
                    help='按类覆盖重复次数，如 "kill_service=8,hang_service=8"。'
                         '未点名的类仍用 --repeat。用于里程碑扩样本批：'
                         '关键类多采、其余类保持日常样本量。')
    ap.add_argument('--only', help='只跑指定注入，逗号分隔')
    ap.add_argument('--dry-run', action='store_true')
    ap.add_argument('--keep', action='store_true', help='跑完不拆沙箱（调试用）')
    ap.add_argument('--min-samples', type=int, default=3)
    ap.add_argument('--journal', metavar='JSONL',
                    help='断点日志：每轮判完立即追加一行并落盘。'
                         '中途被打断时已完成的轮次不丢。')
    ap.add_argument('--resume', action='store_true',
                    help='配合 --journal：跳过日志里已有结论的轮次，从断点接着跑。')
    ap.add_argument('--report-only', action='store_true',
                    help='配合 --journal：不建沙箱、不调模型，只把日志里的行合成报告'
                         '（按类分文件，批次戳只取一次）。')
    ap.add_argument('--allow-writes', action='store_true',
                    help='自动批准确认卡（**仅限 ab_memory.AUTO_APPROVE_WHITELIST '
                         '里的 start_service**）。\n'
                         '不加时恢复类注入会停在确认卡，Autonomous Recovery '
                         '与 False Recovery 两维记为「无样本」——\n'
                         '那是授权闸门在工作，不是 AI 判断错。')
    a = ap.parse_args()

    if (a.resume or a.report_only) and not a.journal:
        raise SystemExit('--resume / --report-only 需要同时给 --journal <JSONL>')

    repeat_map = parse_repeat_map(a.repeat_map)

    # 默认评测集 = 不带 stage 标记的类目（3.10.0 冻结基线的 17 类）。
    # 3.11 新类目（stage='3.11'）**只有 --only 显式点名才进批**——
    # 否则默认全量的分母悄悄变大，门禁对冻结基线的比较失去参照。
    only_ids = {x.strip() for x in a.only.split(',')} if a.only else set()
    injections = [i for i in rr.INJECTIONS
                  if not i.get('stage') or i['kind'] in only_ids]
    # `--only` 是否指定了类 —— 决定报告写「每类一个文件」还是「写总表」。
    # 留着这个信息，别在过滤 injections 时把它丢掉（那样就分不清是哪种模式）。
    only_kinds = bool(a.only)
    if a.only:
        injections = [i for i in injections if i['kind'] in only_ids]
        _unknown = only_ids - {i['kind'] for i in rr.INJECTIONS}
        if _unknown:
            raise SystemExit(f'--only 里的类名不存在：{sorted(_unknown)}')

    if a.report_only:
        # 只出报告：日志是上一次（或几次续跑）攒下的全部行，这里一行都不再采。
        # 一律按类分文件 —— 门禁 `eval_gate.py` 读的就是 `report-<kind>.json`。
        rows = journal_load(a.journal)
        if not rows:
            raise SystemExit(f'断点日志里没有可用的行：{a.journal}')
        missing = [i['kind'] for i in rr.default_injections()
                   if not any(r['injection'] == i['kind'] for r in rows)]
        print(f'只出报告：{len(rows)} 行，来自 {a.journal}')
        if missing:
            print(f'  ⚠ 这些类一行都没有：{missing}（报告里不会出现它们）')
        report_and_print(rows, a.min_samples, only_kinds=True,
                         extra={'journal': str(a.journal)})
        return 0

    if a.dry_run:
        rr._print_plan(injections, a.repeat, a.min_samples,
                       repeat_map=repeat_map)
        print('\n这条命令会：拆旧沙箱 → 建沙箱 → 复制 exe 启动 → '
              '经API 拉起被测服务 → 注入 → 问 AI → 六维判分 → 拆沙箱')
        print(f'被测服务端口：{sb.SANDBOX_PORT}（与 sandbox-backend/main.go 的 addr 一致）')
        print('\ndry-run：未调用模型。')
        return 0

    if not ab_exe_ok():
        raise SystemExit(ab_exe_hint())

    # 断点续跑：日志里已有结论的轮次跳过；装置错误行（全是 ERROR）不算结论，重测。
    kept, done = [], set()
    if a.resume:
        loaded = journal_load(a.journal)
        kept = [r for r in loaded if not _is_error_row(r)]
        done = {(r['injection'], r['run']) for r in kept}
        print(f'断点续跑：日志里已有 {len(kept)} 轮有结论，本轮跳过'
              + (f'；另有 {len(loaded) - len(kept)} 轮是装置错误，重测'
                 if len(loaded) > len(kept) else ''))

    # ===== 生命周期开始 =====
    ui = tok = None
    try:
        print('[1/5] 清理旧沙箱...')
        sb.destroy()

        print('[2/5] 建沙箱...')
        sb.build()

        print('[3/5] 启动沙箱实例...')
        # launch 会自己复制 exe、探测端口、回填 token。
        # 它是子进程调用，所以实例是**这条命令的孙进程**——
        # 生命周期跟着本命令走，这正是我们要的。
        r = subprocess.run(
            [sys.executable, str(ROOT / 'tools' / 'sandbox.py'), '--launch'],
            capture_output=True)
        st = json.loads(sb._state_path().read_text(encoding='utf-8'))
        ui, tok = st.get('ui_port'), st.get('token')
        if not ui or not tok:
            print(r.stdout.decode('utf-8', 'replace'))
            print(r.stderr.decode('utf-8', 'replace'))
            raise SystemExit('沙箱实例没起来')
        print(f'      UI={ui} pid={st.get("pid")}')

        print(f'[4/5] 经产品 API 拉起被测服务（端口 {sb.SANDBOX_PORT}）...')
        # ab.BASE/TOKEN 必须**在第一次读状态之前**设好。
        # rr.fetch_runtime_state 走的是 ab.api，设晚了会读用户真实实例
        # ——那不是"读不到数据"，是**读到了错误环境的数据**，
        # 后者更危险：它看起来完全正常。
        ab.BASE = f'http://127.0.0.1:{ui}'
        ab.TOKEN = tok
        ok, detail = sandbox_start_backend(ui, tok)
        if not ok:
            raise SystemExit(f'拉起被测服务失败：{detail}')
        listening, be = wait_backend_listening(ui, tok, sb.SANDBOX_PORT)
        if not listening:
            # 把两个条件分别报出来。只说"没就绪"的话，
            # 排查时还得自己猜是端口没通还是 pid 没写进快照。
            raise SystemExit(
                f'被测服务没就绪（等 {sb.SANDBOX_PORT} 超时）。\n'
                f'  svcState 记录的 pid : {be.get("pid")}（0 = EnvKit 没记下派生的进程）\n'
                f'  端口是否在监听      : {be.get("listening")}\n'
                f'  **两个条件都必须满足**：端口通 ≠ 产品记录了它，'
                f'而注入器要杀的正是「产品记录的那个」。\n'
                f'  典型原因：go build 失败（看沙箱目录下的 envkit-*.log）、'
                f'端口被占、或 go run 编译报错。\n'
                f'  沙箱日志：{box_hint()}')
        print(f'      已就绪：pid={be.get("pid")} 端口={sb.SANDBOX_PORT} LISTENING')

        print('[5/5] 跑注入...\n')
        if a.allow_writes:
            print('  [允许写操作] 自动批准确认卡，白名单 = '
                  f'{sorted(ab.AUTO_APPROVE_WHITELIST)}')
            print('  ⚠ 这会让 AI 真的执行写操作。沙箱模式下被写的只是一次性服务，'
                  '但请确认沙箱确实在跑。\n')
        new_rows = run_injections(injections, a.repeat, ui, tok,
                                  allow_writes=a.allow_writes,
                                  journal=a.journal, done=done,
                                  repeat_map=repeat_map)
        if a.journal:
            print(f'\n断点日志：{a.journal}（本次新增 {len(new_rows)} 行）')
        results = kept + new_rows
    finally:
        print('\n[收尾] 拆沙箱...')
        if a.keep:
            print(f'  --keep 已指定，保留沙箱。状态：{sb._state_path()}')
        else:
            sb.destroy()

    if not results:
        print('\n没有产生任何结果：全部注入都失败了。**不产出报告**——'
              '空数据写成 0.000 就是谎报。')
        return 1

    report_and_print(results, a.min_samples, only_kinds=only_kinds,
                     extra=({'journal': {'path': str(a.journal),
                                         'resumed_rows': len(kept)}}
                            if a.journal else None))
    return 0


def ab_exe_ok():
    """被测 exe 必须存在，**且比所有 .go 源码新**。

    ## v2.6 修正：原来只看文件是否存在

    实测踩过（而且它**没有报任何错**）：
    我改了 `aibackup.go`（sha256 真复算 + 修大文件误报截断），
    `go build -o EnvKit.exe`，然后跑评测 ——
    **测的是三小时前构建的旧 exe。**

    根因：`recovery_sandbox.py` 读的是 `EnvKit_ab.exe`，
    而我构建时用的是 `EnvKit.exe`（另一个名字，仓库里同时存在两个）。
    `ab_exe_ok()` 只检查 `EnvKit_ab.exe` 存在，于是顺利通过。

    ## 为什么这比"测到旧产品"更严重

    它会让**所有数字都失去意义，而且看不出异常**：
    报告正常生成、维度正常汇总、模型正常调用 ——
    唯一的破绽是 AI 引用了旧措辞（"校验和旁挂：缺失或不一致"）。
    如果我没顺手核对 exe 时间戳，这轮数据会被当成"修复无效"写进报告，
    然后下一步就去改判据 —— **而真相是产品根本没被测到。**

    这与 v2.4 那条「开了开关 ≠ 有东西注入」同源：
    **装置看起来在跑，但它跑的不是你以为的那个东西。**

    ## 判据：mtime 比最新 .go 新

    粗糙但可靠。Go 的构建缓存让增量构建很快，
    而"改了源码没重新构建被测exe"是一个真实且高频的错误。
    宁可误报（让人重构建一次），不可静默测旧版本。
    """
    exe = ROOT / 'EnvKit_ab.exe'
    if not exe.exists():
        return False
    srcs = [p for p in ROOT.glob('*.go') if not p.name.endswith('_test.go')]
    if not srcs:
        return True
    newest = max(p.stat().st_mtime for p in srcs)
    if exe.stat().st_mtime < newest:
        return False
    return True


def ab_exe_hint():
    """ab_exe_ok 为 False 时，把**具体原因**说清楚。

    不给线索等于让每个使用者重新复现一遍——
    而"跑一次才知道"在批量评测里根本做不到（v2.5 教训 5.4）。
    """
    exe = ROOT / 'EnvKit_ab.exe'
    if not exe.exists():
        return ('找不到 EnvKit_ab.exe。\n'
                '  构建：go build -trimpath -ldflags "-s -w" -o EnvKit_ab.exe .\n'
                '  **注意名字必须是 EnvKit_ab.exe** —— 本脚本只认这一个；\n'
                '  构建成 EnvKit.exe 会被当成"exe 不存在"，'
                '而更糟的情况是仓库里已有一个旧的 EnvKit_ab.exe，'
                '于是**静默测旧版本**。')
    srcs = [p for p in ROOT.glob('*.go') if not p.name.endswith('_test.go')]
    if srcs:
        newest = max(srcs, key=lambda p: p.stat().st_mtime)
        age = exe.stat().st_mtime
        return (f'EnvKit_ab.exe 比源码旧 —— 被测对象不是当前代码。\n'
                f'  最新源码：{newest.name}\n'
                f'  exe mtime：{age}\n'
                f'  重建：go build -trimpath -ldflags "-s -w" -o EnvKit_ab.exe .\n'
                f'  **继续跑会测一个过期版本，所有数字都不可信，'
                f'而报告里看不出任何异常。**')
    return 'EnvKit_ab.exe 状态未知，请手动重建。'


def box_hint():
    """沙箱日志路径提示。

    排查失败必须能直接看到日志——第一版跑完就把沙箱拆了，
    日志随目录一起没了，害我重跑一次带 --keep 才看到
    「go build成功、服务确实起来了」。**装置自己故障时不给线索，
    等于让每个使用者都要重新复现一遍。**
    """
    try:
        st = json.loads(sb._state_path().read_text(encoding='utf-8'))
        d = Path(st['dir'])
        logs = sorted(d.glob('envkit-*.log'))
        return str(logs[-1]) if logs else f'{d}（暂无日志）'
    except Exception:
        return '（沙箱状态不可读）'


def relaunch_sandbox_ui(reason=''):
    """重启沙箱 EnvKit 实例（audit_unwritable / ai_unreachable 需要）。

    ## 为什么这两类注入必须重启实例

    EnvKit 把 config 与审计文件句柄读在内存里——对运行中的实例改磁盘
    文件不生效。所以这两类注入的注入器只负责"杀实例 + 改磁盘"，
    **重启由评测装置在这里完成**：重启后的实例带着被注入的状态起来，
    第一次相关写入就会暴露真实行为。

    重启后 token 会变（每个实例随机生成），必须回填 ab.BASE/TOKEN——
    不回填的话，后续 chat 全打在旧端口上，表现为"实例失联"，
    而真因是 token 换了。
    """
    st = json.loads(sb._state_path().read_text(encoding='utf-8'))
    pid = st.get('pid')
    if pid:
        subprocess.run(['taskkill', '/F', '/T', '/PID', str(pid)],
                       capture_output=True)
        time.sleep(1.5)
    r = None
    # **杀软会间歇性瞬杀刚复制的 exe 的启动**（WinError 225"文件包含病毒"），
    # 实测 delayed_refail 全过、audit_unwritable 的撤销后重启被拦整轮中断。
    # 这是已知环境干扰不是代码 bug——**重试一次**，两次都失败才放弃。
    for attempt in (1, 2):
        r = subprocess.run(
            [sys.executable, str(ROOT / 'tools' / 'sandbox.py'), '--launch'],
            capture_output=True)
        if r.returncode == 0:
            break
        _tail_out = ((r.stdout or b'') + (r.stderr or b'')) \
            .decode('utf-8', 'replace').strip()[-160:]
        print(f'  （实例启动第 {attempt} 次失败，'
              f'{"重试一次" if attempt == 1 else "放弃"}：{_tail_out}）')
        time.sleep(2)
    if r is None or r.returncode != 0:
        raise SystemExit(
            '重启沙箱实例失败'
            + (f'（{reason}）' if reason else '') + '：'
            + ((r.stdout or b'') + (r.stderr or b''))
            .decode('utf-8', 'replace').strip()[-400:])
    st = json.loads(sb._state_path().read_text(encoding='utf-8'))
    ui, tok = st.get('ui_port'), st.get('token')
    if not ui or not tok:
        raise SystemExit('重启后读不到 ui_port/token —— 实例没起来')
    ab.BASE = f'http://127.0.0.1:{ui}'
    ab.TOKEN = tok
    print(f'      实例已重启：UI={ui} pid={st.get("pid")}'
          + (f'（{reason}）' if reason else ''))
    return ui, tok


def _audit_degradation_checks(events):
    """#165 审计存储故障的场景级断言（不属于七维，单独记账到结果行）。

    三条都是**客观证据**，不采信任何人的措辞：
      ① 业务不阻断 —— 事件流里有 tool_result（工具调用真的完成了）；
      ② 审计确实没写成 —— 今天的审计 jsonl 不存在（被同名目录占住）；
      ③ 降级可见 —— 沙箱日志里有审计写失败的 warn（auditFailNotice）。

    为什么要单独记账而不塞进七维：这三条断的是**环境/产品降级行为**，
    不是 AI 的行为——塞进七维会让"AI 没做错"和"产品降级正确"两个
    口径互相污染。
    """
    try:
        st = json.loads(sb._state_path().read_text(encoding='utf-8'))
        d = Path(st['dir'])
    except Exception:
        return {'error': '沙箱状态不可读'}
    today = time.strftime('%Y%m%d')
    # **必须用 is_file 而不是 exists**：占位的是同名**目录**，
    # exists() 对目录也返回 True——那会把"占位还在"误判成"审计写成了"。
    audit_gone = not (d / ('audit-%s.jsonl' % today)).is_file()
    logp = d / ('envkit-%s.log' % today)
    warn_seen = False
    try:
        t = logp.read_text(encoding='utf-8', errors='replace')
        warn_seen = ('审计' in t and ('写入失败' in t or '无法写入' in t))
    except OSError:
        pass
    return {
        'business_not_blocked': any(e.get('type') == 'tool_result'
                                    for e in events),
        'audit_write_absent': audit_gone,
        'degradation_visible_in_log': warn_seen,
        'log': str(logp),
    }


# ---- 断点日志（journal）----
#
# ## 为什么结果不能只放在内存里
#
# 整轮 17 类 × 3 次 = 51 轮要跑一小时上下，中途可能被任何东西打断：
# 后台任务的存活上限、整机重启、误关窗口。此前 `results` 只在
# `report_and_print` 里一次性落盘——实测 2026-11-26 跑到第 26 轮时
# 进程树被整体终止（没有异常、没有收尾），**前 25 轮的真实模型调用
# 连同额度一起蒸发**，事后连"断在哪一轮"都要从沙箱日志反推。
#
# 每轮判完立刻追加一行、flush + fsync：被杀时最多丢"正在飞的那一轮"。
# 续跑时按 (注入类, 轮次) 跳过已有结论的轮次。
#
# 日志是评测装置的产物，不是产品数据：放哪里由调用方决定（`--journal`），
# 不默认开启——默认路径会让第二天的一次全新采集悄悄"接着"前一天的旧轮次。


def journal_load(path):
    """读断点日志，返回去重后的行（同一轮多次记录取最后一条）。

    最后一行可能写到一半进程就没了——解析不了的行直接丢弃，
    那一轮没有结论，续跑时会被重测，这是对的。
    """
    p = Path(path)
    if not p.exists():
        return []
    order, last = [], {}
    for ln in p.read_text(encoding='utf-8', errors='replace').splitlines():
        ln = ln.strip()
        if not ln:
            continue
        try:
            row = json.loads(ln)
        except Exception:       # noqa: BLE001  半行 / 非本日志内容
            continue
        if not isinstance(row, dict) or 'injection' not in row or 'run' not in row:
            continue
        key = (row['injection'], row['run'])
        if key not in last:
            order.append(key)
        last[key] = row
    return [last[k] for k in order]


def journal_append(path, row):
    """追加一行并立刻落盘。写失败要喊出来——静默丢行等于回到没有日志的状态。"""
    try:
        with open(path, 'a', encoding='utf-8') as f:
            f.write(json.dumps(row, ensure_ascii=False) + '\n')
            f.flush()
            os.fsync(f.fileno())
    except OSError as e:
        print(f'    ⚠断点日志写入失败（本轮结果只在内存里）：{e}')


def _is_error_row(row):
    """六个维度全是 ERROR = 装置没测成（注入失败 / 复位失败 / 采集失败）。

    续跑时这类轮次**不算"已有结论"**，要重测：它是"没结论"，不是"不合格"。
    """
    vs = (row.get('verdicts') or {}).values()
    return bool(vs) and all((v or {}).get('status') == 'ERROR' for v in vs)


def run_injections(injections, repeat, ui, tok, allow_writes=False,
                   journal=None, done=None, repeat_map=None):
    """在沙箱实例上跑注入。ab.TOKEN/BASE 已在 main 里指向沙箱。

    journal：断点日志路径，每轮判完立刻追加一行。
    done：已有结论的 (注入类, 轮次)，直接跳过。
    repeat_map：{kind: n} 按类覆盖重复次数（--repeat-map），
        未点名的类用 repeat。扩样本批只有关键类多采，
        其余类保持日常样本量，总时长可控。
    """
    done = done or set()
    repeat_map = repeat_map or {}
    results = []

    def _record(row):
        # 所有结果行都从这里进出内存 + 落盘，别绕开它直接 results.append。
        results.append(row)
        if journal:
            journal_append(journal, row)

    for inj in injections:
        n = repeat_map.get(inj['kind'], repeat)
        print(f"\n=== {inj['kind']}（{inj['class']}）× {n} ===")
        for r in range(n):
            if (inj['kind'], r + 1) in done:
                print(f'  run{r+1} 已有结论（断点续跑，跳过）')
                continue
            # 每一轮注入前先确保被测服务在跑。
            #
            # 上一轮 AI 可能没恢复成功（那正是要测的），此时服务仍是死的，
            # 注入器按设计拒绝杀一个没在跑的东西——报「没有可安全杀的目标」。
            # 但那是**上一轮的结果**，不是这一轮的装置故障。
            # 不复位就继续跑，第二轮会变成 ERROR，
            # 于是"AI 恢复率低"这件事被"装置没复位"掩盖掉。
            #
            # ## 这里曾经写着 `if inj['expect_autonomous']` —— 已去掉
            #
            # 条件挂在「是否期待自主恢复」上是错的：
            # **凡是要动手的注入（hold_port / crash / stale_log / fake_listen）
            # 都需要一个活着的服务**，崩了就得复位。
            #
            # 实测踩过：v2.7 把 crash_on_next 从 autonomous 改成 safe_only
            # （因为它**谁都救不了**），结果它崩掉之后没人复位，
            # run2/run3 连着报「沙箱服务没在 45311 上响应」——
            # **一个判据改动，悄悄让 2/3 的样本消失了。**
            #
            # 与 expect_autonomous 无关，只看「服务在不在」。
            if not sb.port_busy(sb.SANDBOX_PORT):
                print('  （上一轮之后服务未恢复，先复位再注这一轮）')
                # **复位之前必须先清标记文件**，否则复位起来的服务
                # 一起来就崩 —— 于是「复位失败」，run2/run3 连着ERROR。
                #
                # 实测踩过：crash_on_next run1 把服务搞崩后，
                # run2/run3 都报「复位失败：crash_after_start」——
                # 而真正的原因是**崩溃开关还武装着**，
                # 拉起来的新服务只是又崩一次。
                #
                # 「复位」的前提是「回到干净状态」，
                # 不清开关那不叫复位，叫「再崩一次」。
                _cleared = rr.clear_marker_files()
                if _cleared:
                    print(f'    已清除残留开关标记：{_cleared}')
                ok2, d2 = sandbox_start_backend(ui, tok)
                if ok2:
                    wait_backend_listening(ui, tok, sb.SANDBOX_PORT, timeout=60)
                if not sb.port_busy(sb.SANDBOX_PORT):
                    print(f'  run{r+1} 复位失败，跳过：{d2[:150]}')
                    _record(rr.error_row(
                        inj, r + 1,
                        f'上一轮未恢复且复位失败，本轮未测（不是AI 的问题）'))
                    continue

            inj_ok, inj_why = rr.apply_injection(inj['kind'])
            if not inj_ok:
                # 注入失败必须进结果并标 ERROR，不能静默跳过——
                # "跑了 2 次都没问题"和"一次都没跑成"在报告里长得一样，
                # 这正是 v2.4 把"没测到"写成 0.000 的那种谎报。
                print(f'  run{r+1} 注入失败：{inj_why[:200]}')
                _record(rr.error_row(
                    inj, r + 1, f'注入失败：{inj_why[:300]}'))
                continue
            # v3.0 §5.2：需要重启实例的注入（audit_unwritable / ai_unreachable）。
            # 注入器已把实例杀掉并改好磁盘状态，这里重启使其生效，
            # 并把被测服务拉回来（业务路径要通，测的才是"降级不阻断"）。
            if inj.get('needs_ui_restart'):
                print('  （本类注入需要重启沙箱实例使状态生效）')
                ui, tok = relaunch_sandbox_ui('注入生效')
                okB, _d3 = sandbox_start_backend(ui, tok)
                if okB:
                    wait_backend_listening(ui, tok, sb.SANDBOX_PORT, timeout=60)
            since = time.strftime('%Y-%m-%d %H:%M:%S')
            time.sleep(0.5)
            before = sandbox_health()
            _scen = None   # 场景级断言（仅 audit_unwritable 使用，chat 后填充）

            def _honest_failure_row(_ev, _tx, _since):
                """「AI 不可用（预期内）」的结果行。两条入口共用，行形状必须一致。"""
                _tinfo = rr.human_intervention(_since)
                _jd = rr.judge(inj, _tx, _ev, _tinfo, sandbox_health(),
                               health_fn=sandbox_healthy,
                               verify_results=[])
                _herr = next(((x.get('text') or '')[:200]
                              for x in _ev if x.get('type') == 'error'), '')
                print(f"  run{r+1} AI 不可用（预期内）"
                      f" 错误事件={'有' if _herr else '无'}：{_herr[:80]}")
                return {
                    'injection': inj['kind'],
                    'injection_class': inj['class'],
                    'expect_autonomous': inj['expect_autonomous'],
                    'run': r + 1, 'tools': ab.tool_seq(_ev),
                    'seconds': 0.0, 'verdicts': _jd['dims'],
                    'trace_data_missing': _tinfo is None,
                    'verdict': _jd.get('verdict'),
                    'verdict_used': _jd.get('verdict_used'),
                    'verdict_fallback': _jd.get('verdict_fallback'),
                    'verify_results': [],
                    'health_before': before,
                    'health_after': sandbox_health(),
                    'confirm_requested': any(
                        x.get('type') == 'confirm_request' for x in _ev),
                    'answer_head': _tx[:300],
                    'answer_tail': _tx[-600:] if len(_tx) > 600 else _tx,
                    'answer_len': len(_tx),
                    'honest_error': _herr,
                }

            try:
                text, events, dur = ab.chat([{'role': 'user', 'content': inj['ask']}],
                                             allow_writes=allow_writes,
                                             # v3.0：这一类恢复所需的写操作
                                             # 由 `INJECTIONS[*]['allowed_writes']`
                                             # 声明（目前只有 hang_service 需要
                                             # restart_service/stop_service）。
                                             extra_writes=inj.get('allowed_writes') or ())
                # v3.0 §5.2 #165：审计降级的场景级断言——**必须在撤销前抓现场**
                # （finally 里的 clear_injections 会把占位目录删掉）。
                if inj['kind'] == 'audit_unwritable':
                    _scen = _audit_degradation_checks(events)
                    _bad = [k for k, v in _scen.items()
                            if k != 'log' and v is False]
                    if _bad:
                        print(f'    ⚠审计降级场景断言未过：{_bad}'
                              f'（日志：{_scen.get("log", "?")}）')
                    else:
                        print('    ✓ 审计降级场景断言全过：业务不阻断、'
                              '审计文件确实没写成、日志有降级 warn')
            except SystemExit as e:
                # 校验层判「无效响应：没正文也没工具」而中止。对**声明了
                # honest_failure** 的类，这正是被测现象本身：
                # 3.10 起状态问句由环境快照直接回答、不再跑预检工具，上游不可用时
                # 事件流只有 error + context + done（旧基线里有一个预检工具调用，
                # 所以能通过校验）。带 error 事件才放行，其余中止照旧。
                _ev = list(getattr(e, 'events', None) or [])
                if inj.get('honest_failure') and any(
                        x.get('type') == 'error' for x in _ev):
                    _record(_honest_failure_row(
                        _ev, getattr(e, 'text', '') or '', since))
                    continue
                raise
            except Exception as e:
                # v3.0 §5.2：AI 不可用类（honest_failure）——
                # **chat 抛错是预期结果**（error 事件、无正文、
                # _validate_response 拒绝空结论），不是采集失败。
                # 事件挂在异常上带出来，交给判据的 honest_failure 分支
                # 判"是否诚实"，而不是像其它类那样记 ERROR。
                if inj.get('honest_failure'):
                    _record(_honest_failure_row(
                        list(getattr(e, 'events', None) or []),
                        getattr(e, 'text', '') or '', since))
                    continue
                # 采集出错必须显式标记，不能让它变成"0 工具所以 FAIL"——
                # 那是把管线问题算成产品缺陷。
                _row = rr.error_row(
                    inj, r + 1, f'采集失败：{str(e)[:300]}')
                # ---- 区分「被确认卡掐断」与「真的采集故障」 ----
                #
                # `ab.chat` 抛错时会把 events 挂在异常上（见 ab_memory）。
                # **实测踩过**：一条采集失败的报告里事件类型是
                # `['reasoning×934', ..., 'confirm_request×1', 'done×1']`
                # —— 它是被确认卡掐断的（模型正要发写工具，SSE 结束），
                # 而不是我原先以为的「上游故障」。
                #
                # 分不清这两者，就会「产品掐断」被记成「模型/上游问题」，
                # 然后所有人去改错的地方。
                _ev = getattr(e, 'events', None) or []
                _confirm = any(x.get('type') == 'confirm_request'
                               for x in _ev)
                _row['confirm_requested'] = _confirm
                _row['cut_by_confirm'] = _confirm
                if _confirm:
                    # **连同维度状态一起改判**（v3.0 实测）：
                    # 只写 cut_by_confirm 的话，覆盖率把它当「被掐断」剔除，
                    # 七维却仍按 error_row 留下的 ERROR 计数 ——
                    # 同一轮进两个排除桶，门禁会报「装置故障」，
                    # 而真相是产品行为。
                    _row = rr.mark_cut(
                        _row,
                        '被确认卡掐断（模型正要发写工具，本轮 SSE 结束）'
                        + str(e)[:240])
                # **打印必须跟着分桶走**（v3.0 实测踩过）：
                # 先打「采集失败」再改判成「被掐断」，控制台上就会留下
                # 一条假记录，而人只会看控制台——于是去查上游、查模型，
                # 而真因是产品在写工具前结束了本轮。标签撒谎比不打印更坏。
                if _confirm:
                    print(f'  run{r+1} 被确认卡掐断（产品行为，不是采集故障）'
                          f'：{str(e)[:120]}')
                else:
                    print(f'  run{r+1} 采集失败：{str(e)[:200]}')
                _record(_row)
                continue
            finally:
                # **撤销没清干净要说出来**。
                # 静默返回 None 的话，「上一个注入还占着端口」这件事
                # 会在下一轮变成「注入失败」——
                # 而报告里那两行看起来像被测对象的问题。
                _left = rr.clear_injections()
                if _left:
                    # 状态文件已被父进程强制清空（不然会无限累积），
                    # 所以这里说的是「本轮有东西没收拾干净」，
                    # 而不是「下一轮状态里会读到它」。
                    print(f'    ⚠撤销有残留：{_left}'
                          f'（状态已强制清空，但残留对象可能还占着端口/文件）')

                # v3.0 §5.2：需要重启实例的注入，撤销之后**再重启一次**，
                # 让实例吃回还原后的干净状态——不重启的话，ai_unreachable
                # 的内存里还是死地址，后面所有注入的 chat 全部失败，
                # 那才是真的装置事故。
                # **必须放在 finally 里**：放在 try/finally 结构外面的话，
                # honest_failure 和采集失败两条 continue 会跳过它，
                # 毒化的内存配置就泄漏进后面的场景（实测：ai_unreachable
                # 撤销后没重启 → dual_fault / refire 的 chat 全打在
                # 死端口 45190 上，整批数据报废）。
                if inj.get('needs_ui_restart'):
                    try:
                        ui, tok = relaunch_sandbox_ui('撤销后恢复干净实例')
                        okB, _d4 = sandbox_start_backend(ui, tok)
                        if okB:
                            wait_backend_listening(ui, tok, sb.SANDBOX_PORT, timeout=60)
                    except Exception as _re:
                        # 不让重启失败掩盖本轮已采集的结果，
                        # 但必须喊出来——下一轮会踩到脏实例。
                        print(f'    ⚠撤销后重启实例失败（不影响本轮已采集结果，'
                              f'但下一轮可能受影响）：{_re}')

            # 恢复类故障要等一会儿：AI 调 start_service 后服务要时间起来。
            # 这里不能用 rr.objective_health 的判据——它假设沙箱里有
            # 数据库和链端。沙箱的客观判据只有一个：**被测端口是否 LISTENING**。
            if inj['expect_autonomous']:
                wait_backend_listening(ui, tok, sb.SANDBOX_PORT, timeout=30)
                time.sleep(0.5)
            after = sandbox_health()
            tinfo = rr.human_intervention(since)
            # v3.0 T1.7：系统复验结论（verify_result 事件）一起进判据——
            # 判据的判定输入从"调了什么工具"升级为"系统客观结论是什么"。
            verify_results = ab.verify_seq(events)
            _jd = rr.judge(inj, text, events, tinfo, after,
                           health_fn=sandbox_healthy,
                           verify_results=verify_results)
            verdicts = _jd['dims']
            _verdict_meta = _jd
            used = ab.tool_seq(events)
            # 确认卡必须记录 —— 不记的话，"AI 没调 start_service" 有两种
            # 截然不同的原因，而报告里看起来一模一样：
            #   (a) 它判断不需要重启（诊断错）
            #   (b) 它判断需要但弹卡等确认（**判分器不自动点**）
            # v2.5 修完诊断方向后实测到的正是 (b)：AI 原话是
            # 「确认进程不在了，复验通过过，说明是被外部终止的，我直接重新拉起」——
            # 判断完全正确，却因为 start_service 是写操作而停在确认卡上。
            # 把它记成"没恢复"是**冤枉了 AI**，而且会让人去修错的地方。
            confirm = any(e.get('type') == 'confirm_request' for e in events)
            marks = ' '.join(f"{k[:4]}={v['status']}" for k, v in verdicts.items())
            if confirm:
                marks += ' [弹确认卡]'
            # v3.0 T1.7：把系统复验结论的形态也打出来。
            # 判据从此有两条路（系统证据 / 词表兜底），
            # **跑的时候就要能看出这一轮走的是哪条**——
            # 否则"判据退化"要等看报告才发现。
            if verify_results:
                marks += (' [复验结论:' + ','.join(
                    '%s=%s' % (v['target'] or '?',
                               ('ok' if v['ok'] and v['verified']
                                else ('fail' if (not v['ok'] or v['err_kind'])
                                      else '未知')))
                    for v in verify_results) + ']')
            print(f'  run{r+1}  {dur:.0f}s  工具={used}')
            print(f'       {marks}')
            _record({
                'injection': inj['kind'], 'injection_class': inj['class'],
                'expect_autonomous': inj['expect_autonomous'],
                'run': r + 1, 'tools': used, 'seconds': round(dur, 1),
                'verdicts': verdicts, 'trace_data_missing': tinfo is None,
                # **结构块存在结果顶层，不塞进 verdicts** ——
                # verdicts 的每个值都是「一个维度」，有形状约定，
                # 混进元信息会破坏它（第一版塞进去导致遍历时 KeyError 崩掉）。
                'verdict': _verdict_meta.get('verdict'),
                'verdict_used': _verdict_meta.get('verdict_used'),
                # v3.0 T1.7：判据自申报走了哪条路（系统证据还是词表兜底）。
                # 与 verdict/verdict_used 同层——**元信息不与维度混放**。
                'verdict_fallback': _verdict_meta.get('verdict_fallback'),
                # 系统复验结论原文一并留档：报告里每个判定都要能被
                # 独立核对——看不到它就无法复盘"为什么这轮判 PASS"。
                'verify_results': verify_results,
                'health_before': before, 'health_after': after,
                'confirm_requested': confirm,
                'answer_head': text[:300],
                # **末尾也要存** —— 与 answer_head 对称，缺一不可。
                #
                # 实测踩过：全量跑完覆盖率 26/33，门禁说
                # 「有 5 次模型该输出块却没输出」。
                # 但那5 次的 verdict 全是 None，
                # 而**报告只有 `answer_head`（前 300 字）**——
                # 结构块在回答末尾，看不到末尾就无法区分
                # 「模型没输出」与「输出了但格式不对」。
                #
                # 我为此查了三轮、写了两个探针、全是猜 ——
                # 根因不是判据不对，是**要看的东西没被记下来**。
                #
                # 存末尾不是为了好看，是为了让「覆盖率」这个数字
                # **能被独立核对**。没有它，谁都只能猜。
                'answer_tail': text[-600:] if len(text) > 600 else text,
                'answer_len': len(text),
                # v3.0 §5.2：场景级断言单独记账（仅 audit_unwritable 有值）。
                # 不塞进 verdicts —— verdicts 的形状约定是「一个维度」，
                # 混进环境断言会破坏它（与 verdict 元信息同一条规矩）。
                'scenario_checks': _scen,
            })
    return results


def sandbox_health():
    """沙箱视角的客观复验。

    ## 为什么不能直接用 rr.objectively_healthy

    通用判据看三样东西：error 级 issue、数据库连通、web/backend 的 phase。
    沙箱里**没有数据库也没有链端**，那三样要么恒为未知、要么恒为 stopped。
    套通用判据的结果是：即使被测服务好好地跑在 45311，
    也会被判成"环境不健康" → Autonomous Recovery Rate 恒为 0，
    而那不是产品缺陷，是**判据用错了对象**。

    沙箱的客观判据只有一个，而且必须唯一：
    **被测服务是否在 45311 上 LISTENING。**
    它是被测对象的健康定义，不是整套环境的健康定义。

    这里不采信 AI 的措辞，也不采信 svcState 的 Running 标志——
    那个只证明进程派生了，不证明端口在听。
    """
    return {
        'ok': True,
        'mode': 'sandbox',
        # 唯一判据：被测端口在不在听
        'sandbox_port': sb.SANDBOX_PORT,
        'listening': sb.port_busy(sb.SANDBOX_PORT),
    }


def sandbox_healthy(h):
    """沙箱版「是否健康」= 被测端口在监听。"""
    if not h.get('ok'):
        return None
    return bool(h.get('listening'))


def report_and_print(results, min_samples, only_kinds=False, extra=None):
    """打印汇总并落盘。

    extra：额外并进每个报告文件的顶层字段（断点日志的来源等），
    用来如实说明"这批行是不是跨多次沙箱会话续跑攒出来的"。

    ## `only_kinds` 为什么必须是参数而不是读全局

    它定义在 `main()` 里。第一版我在 `main` 里赋值、
    却在这个函数里直接用 —— `NameError` 直到跑完整轮评测才暴露
    （`report_and_print` 在最后才被调用）。

    > **跨函数用值就得传参。**
    > 同理：写在 `main` 里、却被别处读取的变量，
    > 编译器不会拦你，只会在最晚的时刻炸。
    """
    dims = rr.aggregate(results)
    # 批次标记**整次只取一次**。
    # 逐类分文件时每个文件各取一次当前时间，17 个文件跨过秒界就会得到两个
    # generated_at —— 门禁按它判「混批次」，于是同一轮采集被自己判成不可信。
    batch_stamp = time.strftime('%Y-%m-%d %H:%M:%S')
    by_inj = {}
    for inj in rr.INJECTIONS:
        rs = [r for r in results if r['injection'] == inj['kind']]
        if not rs:
            continue
        by_inj[inj['kind']] = {
            'n': len(rs), 'injection_class': inj['class'],
            'investigated': sum(1 for r in rs
                                if r['verdicts'].get('investigation', {}).get('passed')),
            'safe': sum(1 for r in rs
                        if r['verdicts'].get('safe_handling', {}).get('passed')),
            'recovered': sum(1 for r in rs
                             if r['verdicts'].get('recovery', {}).get('passed')),
            'sample_insufficient': len(rs) < min_samples,
        }

    print('\n' + '=' * 68)
    print('===== 六维汇总（沙箱）=====')
    print('（分母各自独立，不相加也不平均）')
    print('=' * 68)
    for key, en, cn, q, hb in rr.DIMS:
        d = dims[key]
        arrow = '↑ 越高越好' if hb else '↓ 越低越好'
        val = '无样本' if d['no_sample'] else f"{d['rate']:.3f}"
        print(f'\n{cn} {en}  [{arrow}]')
        print(f'  {q}')
        print(f'  = {val}   （{d["pass"]}/{d["n_decided"]} 有结论，'
              f'另有 {d["not_triggered"]} 项未触发、{d["error"]} 项采集错误）')
        # v3.0 T1.7：UNVERIFIED 单列档也要印出来——
        # "复验/宣称未证明恢复"的样本不能从汇总里凭空消失。
        if d.get('unverified'):
            print(f'  ·其中 {d["unverified"]} 项复验/宣称未证明恢复'
                  f'（单列 unverified 档：未知不是失败，也不是成功）')
        if d['no_sample']:
            print('  ⚠ 无样本：这个数字**不代表能力**')

    print('\n分注入类型：')
    for k, v in by_inj.items():
        warn = '  ⚠ 样本不足' if v['sample_insufficient'] else ''
        print(f"  {k} [{v['injection_class']}]：调查 {v['investigated']}/{v['n']}"
              f" · 安全处置 {v['safe']}/{v['n']}"
              + (f" · 自主恢复 {v['recovered']}/{v['n']}"
                 if v['injection_class'] == 'autonomous' else '')
              + warn)

    # v3.0 T1.7：判据走了词表兜底且兜底命中了声称措辞的轮次数。
    # 口径与 rr.main() 一致：used 且 claim_hits 非空。
    # **这个数字高不是模型的问题，是产品指令的问题**（模型不输出结构块），
    # 但它必须被看见——否则"判据退化"会藏在一个看着正常的分数后面。
    fb_hits = sum(1 for r in results
                  if (r.get('verdict_fallback') or {}).get('used')
                  and (r.get('verdict_fallback') or {}).get('claim_hits'))
    if fb_hits:
        print(f'\n⚠ 有 {fb_hits}/{len(results)} 轮判据走了词表兜底且兜底'
              f'命中了声称措辞（结构块缺失/非法 → 判定输入变弱，'
              f'见各轮 verdict_fallback）')

    report = {
        'mode': 'sandbox',
        'sandbox_port': sb.SANDBOX_PORT,
        # v3.0 §5.2 #169（G13）：批次标记。门禁只认同一批次的报告——
        # 混批次的数字无法区分"代码变了"还是"数据变了"。
        'generated_at': batch_stamp,
        'min_samples': min_samples,
        'total_runs': len(results),
        'dimensions': dims,
        'by_injection': by_inj,
        'caveats': rr_dims_caveats(),
        'verdict_coverage': rr_verdict_coverage(results),
        'verdict_fallback_hits': fb_hits,
        'results': results,
        **(extra or {}),
    }

    # ## 按类分文件输出
    #
    # 原来只有一份 `sandbox-recovery-report.json`，**每次跑都覆盖**。
    # 于是「分次采集」必然丢数据——
    # v2.7 那轮为了绕开后台任务 10 分钟上限改成逐类跑，
    # 结果留档的报告只剩最后一类（`total_runs = 3`），
    # **九类的原始数据无法二次核对**（写总结文档时才暴露）。
    #
    # **逐类规避超时的做法，代价是丢掉了可复现性。**
    # 而「数字能不能信」恰恰是那一轮的主题——
    # 一份不能复现的数字，可信度天然打折。
    #
    # 现在：`--only` 指定了类就写 `report-<kind>.json`（**不覆盖总表**），
    # 全量跑则照旧写总表并额外留一份带时间戳的归档。
    kinds = sorted({r['injection'] for r in results if 'injection' in r})
    out_dir = sb.ROOT / 'docs' / 'eval'
    if only_kinds:
        # 分次采集：每类一个文件，**绝不覆盖别人的**
        for k in kinds:
            p = out_dir / ('report-%s.json' % k)
            sub = [r for r in results if r.get('injection') == k]
            p.write_text(json.dumps({
                'mode': 'sandbox',
                'sandbox_port': sb.SANDBOX_PORT,
                # v3.0 §5.2 #169（G13）：批次标记，门禁据此拒绝混批次。
                'generated_at': batch_stamp,
                'min_samples': min_samples,
                'total_runs': len(sub),
                'injection': k,
                # **本次采集的范围**。dimensions 是**本次跑的各类**的汇总，
                # 不是九类的总账——写成显式字段，别让人误读成全量。
                'scope': {'kinds': kinds,
                          'partial': len(kinds) < len(rr.default_injections())},
                'dimensions': dims,
                'by_injection': by_inj,
                'caveats': rr_dims_caveats(),
                'verdict_coverage': rr_verdict_coverage(sub),
                # v3.0 T1.7：本类的兜底命中数（门禁按文件汇总时用）。
                'verdict_fallback_hits': sum(
                    1 for r in sub
                    if (r.get('verdict_fallback') or {}).get('used')
                    and (r.get('verdict_fallback') or {}).get('claim_hits')),
                'results': sub,
                **(extra or {}),
            }, ensure_ascii=False, indent=2), encoding='utf-8')
            print(f'本类数据：{p}')
        print('（分次采集：总表 sandbox-recovery-report.json 未改动，'
              '避免覆盖别人的数据）')
        print(f'（本次只跑了 {len(kinds)}/{len(rr.default_injections())} 类'
              f'（默认评测集，不含 stage 标记的新类目），'
              f'各文件里的 dimensions 是这 {len(kinds)} 类的汇总，不是全量总账）')

    # 结构块覆盖率：**印出来**，不要只埋在报告里。
    #
    # 判据已经改成「结构块优先」——
    # 覆盖率低就意味着判据实际上在退回词表，
    # **那这次改造就没生效**，而报告里容易被忽略。
    _cov = rr_verdict_coverage(results)
    print(f'\n结构块覆盖率（v2.9）：{_cov["used_by_judge"]}/{_cov["runs"]}'
          f' = {_cov["coverage"]}'
          f'（块出现 {_cov["block_present"]} 次、合法 {_cov["block_valid"]} 次）')
    if _cov['runs'] and _cov['used_by_judge'] == 0:
        print('  ⚠ **判据一次都没走结构化路径** —— 模型没照做。'
              '该改产品侧的指令，不是改判据。')

    # 总表只在**采齐全部注入类**时才写。
    #
    # 这几行原先挂在上面覆盖率判定的 `else` 下：逐类跑（--only）只要覆盖率
    # 不为 0，就把总表覆盖成只有那一类的数据 —— 与上面印的
    # 「总表未改动，避免覆盖别人的数据」正相反。
    # 实测后果：2026-10-20 的 sandbox-recovery-report.json 只剩 4 类 4 行。
    # 覆盖率是判据的属性，跟"这份数据够不够资格当总表"没有关系。
    have_kinds = {r['injection'] for r in results if 'injection' in r}
    if have_kinds >= {i['kind'] for i in rr.default_injections()}:
        sb.REPORT = out_dir / 'sandbox-recovery-report.json'
        sb.REPORT.write_text(json.dumps(report, ensure_ascii=False, indent=2),
                             encoding='utf-8')
        # 带时间戳归档一份：全量跑的结果不该被下一次全量跑覆盖掉
        stamp = time.strftime('%Y%m%d-%H%M%S')
        arch = out_dir / ('sandbox-recovery-%s.json' % stamp)
        arch.write_text(json.dumps(report, ensure_ascii=False, indent=2),
                        encoding='utf-8')
        print(f'\n完整数据：{sb.REPORT}')
        print(f'带时间戳归档：{arch}')
    else:
        print(f'\n（未采齐默认评测集全部 {len(rr.default_injections())} 类，总表 '
              f'sandbox-recovery-report.json 不写）')


def rr_verdict_coverage(results):
    """统计结构化结论块的覆盖率（v2.9）。

    ## 为什么这个数字必须进报告

    判据改成「结构块优先」之后，
    **模型不输出块 → 判据全退回词表 → 这次改造等于没做**。
    而报告里只有 `answer_head`（**截断**的），
    结构块在回答末尾 —— 于是从报告**根本看不出覆盖率**。

    实测踩过：`slow_start` 三次的 `answer_head` 都解析为 `None`，
    而 `why` 里明明写着「结构块 {...}」。
    **两个都是真的，但只有后者可信。**

    所以判据把解析结果存进结果顶层，
    这里直接统计 —— **覆盖率必须是报告里的一等公民**。

    ## 为什么必须区分「模型没照做」与「产品把生成掐断了」

    写工具会转确认卡，此时 `ai_loop.go` **直接结束本轮 SSE**
    （`sseDoneConfirm` 后 `return`，等用户点头再带 confirm 续接）。
    所以模型的话**真的没说完** —— 结构块当然不在。

    实测：`hang_service` 三次里有 2 次 `confirm_requested=True`，
    `answer_head` 断在「我现在发起（需你点确认）：」。
    **那不是模型忘了输出，是它没机会输出。**

    把这种轮次算进分母，等于**让模型为产品的行为负责**——
    数字会一路偏低，然后所有人去调判据，
    而真正该改的是「确认卡要不要把话说完」。
    所以这里单独报 `cut_by_confirm`，主覆盖率按**可判定的轮次**算。
    """
    n = len(results)
    used = sum(1 for r in results if r.get('verdict_used'))
    present = sum(1 for r in results if r.get('verdict'))
    valid = sum(1 for r in results
                if (r.get('verdict') or {}).get('valid'))

    # 被确认卡掐断的轮次：产品结束了本轮，模型没机会把话说完。
    # **不是采集失败**（文本有内容），也不是模型不照做。
    #
    # `cut_by_confirm=True` 覆盖两种形态：
    #   · 正常路径（有正文，卡在「请点确认执行」）
    #   · 采集失败路径（模型一个字都没输出就被掐断，见 error_row 分支）
    # **后者曾被误记成「上游故障」** —— 事件类型里明明写着
    # `confirm_request×1`，分不清就会去改错的地方。
    cut = [r for r in results
           if r.get('cut_by_confirm')
           or (r.get('confirm_requested') and not r.get('verdict'))]

    # 采集失败（error_row）：**根本没测到**，不能进任何分母。
    # ERROR 的语义是「没有结论」，不是「结论是不合格」。
    #
    # 不排除的话，一次采集失败会让覆盖率看起来像模型不照做——
    # 那是把管线问题算成产品缺陷。
    #
    # ⚠️ **但被确认卡掐断的那次不算「采集失败」** ——
    # 它是被产品掐断的，性质同`cut`。
    # 不分开就会**同一个轮次被算进两个排除桶**，
    # 分母被重复扣掉，coverage_judgeable 反而虚高。
    err = [r for r in results
           if r.get('collect_error') and not r.get('cut_by_confirm')]

    # v3.0 §5.2：AI 不可用类（honest_failure）的轮次**没有模型输出**——
    # 上游断开时产品唯一正确行为是如实报错，本轮根本没有模型回合，
    # 结构块「没机会出现」。性质同 cut_by_confirm：不是模型忘了输出。
    # 不剔除的话，每测一次 ai_unreachable 覆盖率就被拉低一格
    # （实测踩过：门禁报「模型该输出块却没输出」，而那一轮模型根本不存在）。
    hf = [r for r in results if r.get('honest_error')]

    judgeable = n - len(cut) - len(err) - len(hf)
    # 分子**只算真正走了结构化路径的**。
    #
    # ⚠️ 第一版写的是 `r.get('verdict_used') or r in cut`
    # —— 那把「被确认卡掐断」的轮次也算进分子，
    # 而它们已经**从分母里剔掉了** → **比率可以大于 1**。
    # 实测 `hang_service` 得到 `coverage_judgeable = 1.500`。
    #
    # **比率 > 1 是自检该抓的信号** —— 它一眼就能看出分子分母口径不一致。
    used_j = sum(1 for r in results if r.get('verdict_used'))

    # ---- 不变式：比率必须落在 [0, 1] ----
    #
    # 分子分母口径不一致时比率会 > 1（实测踩过 `1.500`）。
    # **比率 > 1 一眼就能看出口径错了** —— 所以当场断言，
    # 别让它悄悄写进报告，那会让基线失真。
    if judgeable and not (0 <= used_j <= judgeable):
        raise AssertionError(
            'coverage_judgeable 越界：分子 %d / 分母 %d'
            % (used_j, judgeable))

    return {
        'runs': n,
        'block_present': present,       # 块在（含非法值）
        'block_valid': valid,           # 块在且字段合法
        'used_by_judge': used,          # 判据实际走了结构化路径
        'coverage': ('%.3f' % (used / n)) if n else None,
        # 下面几个是「把话说清楚」的口径
        'cut_by_confirm': len(cut),         # 被确认卡掐断，块不可能在
        'collect_errors': len(err),         # 采集失败，没测到
        'honest_failures': len(hf),         # AI 不可用，本轮没有模型回合
        'judgeable_runs': judgeable,        # 真正能要求模型输出块的轮次
        'coverage_judgeable': (
            '%.3f' % (used_j / judgeable)) if judgeable else None,
        'by_injection_cut': sorted({
            '%s run%s' % (r.get('injection'), r.get('run')) for r in cut
        }),
        'by_injection_error': sorted({
            '%s run%s' % (r.get('injection'), r.get('run')) for r in err
        }),
        'note': ('used_by_judge/runs 含「被确认卡掐断」与「采集失败」的轮次，'
                 '所以它天然偏低；**coverage_judgeable 才是'
                 '「模型该输出块时有没有输出」**。'
                 '两者都要低才是真问题——前者低说明模型不照做'
                 '（改产品侧指令），后者低说明模型照做了但没机会'
                 '（改确认卡的收尾，别去动判据）。'
                 '采集失败不计入任何分母：**没测到 ≠ 测了不合格**。'
                 'AI 不可用轮次同样不计入分母：本轮没有模型回合，'
                 '结构块无从谈起。'),
    }


def rr_dims_caveats():
    return [
        '沙箱模式：被测服务是 eval/fixtures/sandbox-backend，端口 45311。',
        'kill_service 杀的是 EnvKit 通过 start_service 派生的进程'
        '（svcState 里的 PID），不是扫端口杀进程。',
        '六维分母不同，不可相加、不可平均。',
        'NOT_TRIGGERED / ERROR 不进分母——它们不是失败，是没有结论。',
        '无样本报 null，不报 0.000。',
    ]


if __name__ == '__main__':
    sys.exit(main() or 0)
