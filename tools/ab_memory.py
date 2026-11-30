# -*- coding: utf-8 -*-
"""EnvKit v2.4 经验增益 A/B 对照（真实模型调用）

这一项是 v2.3 的验收标准，拖到 v2.4 才做。ROADMAP 原文：
「能出示『经验增益』的 A/B 对照数据——有经验组与无经验组在真实任务上的
对比。做不到这一点，学习闭环无法证伪。」

## 为什么这个脚本要自己判分，不能靠人看

「经验增益」的口径是三个量：成功率、平均探索轮数、平均耗时。
其中**探索轮数**是 EnvKit 独有的可观测量——它能从 SSE 事件里数出来：
`plan_step` 事件的条数就是 AI 实际调用工具的次数。

**但成功率不能靠"回答看起来对不对"判。** 那会让评测退化成人工打分，
换个评测人就得出不同结论。所以判分全部基于客观事实：
调用了哪些工具（事件流里有）、回答里有没有出现某类措辞（文本里有）。
任务集 `eval/tasks/tasks.json` 里每题的 criteria 都是这种可机械判定的形式。

## A/B 两侧的唯一差异

`POST /api/ai/config {"memory_enabled": true/false}`。
其余完全一致：同一批任务、同一环境、同一模型、同一顺序。

**必须记录的干扰项**：模型有随机性，所以每题跑 3 次取中位数。
只跑一次的话，测的是"这次模型心情好不好"。

## 必须报告负增益

口径 §2.8 明确写了「如果开记忆后某类任务表现变差，要指出来而不是藏起来」。
脚本会把 A/B 两组的每个指标都打出来，**不做"只报好看的"的选择**。

用法：
    # 先起 EnvKit（默认 127.0.0.1:18765）
    python tools/ab_memory.py --dry-run      # 只列计划，不调模型
    python tools/ab_memory.py --group A      # 只跑 A 组
    python tools/ab_memory.py                # A + B 全跑，出报告
"""
import argparse
import json
import re
import statistics
import subprocess
import sys

# **stdout 显式设 UTF-8。**
#
# Windows 上 PowerShell / 重定向给的是 GBK，
# 于是 `print('  ⚠ …')` 会抛 UnicodeEncodeError ——
# 崩在评测中途，看起来像「装置坏了」，而它只是控制台编码。
# recovery_sandbox.py 实测踩过：评测一行都没跑就崩在这里。
try:
    sys.stdout.reconfigure(encoding='utf-8')
except Exception:
    pass

import time
import urllib.parse
import urllib.request
import urllib.error
from pathlib import Path

BASE = 'http://127.0.0.1:18765'
ROOT = Path(__file__).resolve().parent.parent
TASKS_JSON = ROOT / 'eval' / 'tasks' / 'tasks.json'
REPORT = ROOT / 'docs' / 'eval' / 'ab-memory-report.json'
# --only 跑的是「单题验证」，与 A/B 增益是两件事：口径不同、结论不同
# （A/B 看两组差异，单题看某一条判据在这台机器上到底能不能通过）。
# 落到同一个文件里就会互相覆盖：跑一次单题，A/B 的历史数据就没了。
TASK_REPORT = ROOT / 'docs' / 'eval' / 'task-report.json'
# 单轮事件留档：判据说 PASS 之后，复核的人唯一能看的就是这个。
# 只留一个 PASS 在报告里，等于要求复核者重跑一次——而模型每次不同，
# 重跑出来的不是同一件事。
EVENTS_DIR = ROOT / 'docs' / 'eval' / 'events'

# 强制直连。若走本机代理，POST 的 body 会被剥掉——
# EnvKit 侧表现为「AI 收到空请求：请求体未到达服务端」，
# 事件流里只有 error+done，既没有正文也没有工具调用。
# 实测踩过：那一次两组都是「探索 0 轮 / 0.0s」，增益算成 0，
# **看起来像"记忆层没影响"，实际是模型压根没被调用**。
# urllib 默认会读环境变量里的 *_proxy，所以必须显式给空 ProxyHandler。
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

# 与 e2e_agent_test.py 保持一致：探索类只读工具。
# "AI 有没有自己去找"只看它有没有调这些。
EXPLORE_TOOLS = {'list_project', 'search_files', 'read_file',
                 'get_project_brief', 'db_query', 'db_list'}

# AI 把问题反问回用户的典型说法——出现即视为"没自己去查"
BACKTRACK_PHRASES = [
    '你的项目是什么', '请告诉我你的项目', '项目是什么语言', '请问你的项目',
    '方便告诉我项目', '你的项目目录', '能否提供项目',
]


# ---------- 基础设施 ----------
def get_token():
    html = OPENER.open(BASE + '/', timeout=10).read().decode('utf-8')
    m = re.search(r'window.__EK_TOKEN__="([0-9a-f]+)"', html)
    if not m:
        raise SystemExit('取不到 X-EnvKit-Token：EnvKit 没起来？端口对吗？' + BASE)
    return m.group(1)


TOKEN = None


def api(path, body=None, method=None, timeout=180):
    global TOKEN
    if TOKEN is None:
        TOKEN = get_token()
    method = method or ('GET' if body is None else 'POST')
    data = json.dumps(body).encode('utf-8') if body is not None else None
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header('Content-Type', 'application/json')
    req.add_header('X-EnvKit-Token', TOKEN)
    last = None
    for _ in range(3):
        try:
            return json.loads(OPENER.open(req, timeout=timeout).read().decode('utf-8'))
        except (ConnectionResetError, urllib.error.URLError) as e:
            last = e
            time.sleep(2)
    raise last


def set_memory(on):
    """切记忆层开关。这是 A/B 唯一的变量。"""
    api('/api/ai/config', {'memory_enabled': bool(on)})


# ===== 记忆预置 =====
# 第一轮 A/B 测出"无差异"，根因不是记忆层没用，而是**记忆库是空的**：
# B 组虽然开了开关，但 memoriesFor() 按关键词匹配任务文本，
# 库里一条都没有 → 注入量零 → 两组差异全部来自模型随机性。
#
# 所以正式的 A/B 必须先给B 组预置**确实与任务相关**的经验，
# 否则测的是"开不开一个空容器"，不是"经验有没有用"。

# 只对 T01（有探索成本的任务）预置。内容必须是真的、且能被关键词匹配上——
# 写"数据库配置在 main.go"是为了让 A/B 能测出注入是否生效，
# 真实场景里这些经验由用户自己积累。
SEED_MEMORIES = [
    {
        'text': '数据库连接配置是硬编码在 backend/main.go 第 13 行的 InitDB 调用里，'
                '不在任何 .env 或 yaml 配置文件中，不要去配置文件里找',
        'tags': '数据库 配置 位置',
        'always': False,
    },
]


def _list_memories():
    """读现有记忆。

    `/api/memory` 只接受 POST（handleMemory 第 51 行直接挡掉 GET，返回 405），
    读取要走 `/api/lessons`——它 GET 时返回 `{"lessons":[...], "memories":[...]}`
    （memory_api.go:35-46）。
    """
    return api('/api/lessons', None, 'GET').get('memories', [])


def seed_memories(clear_first=True):
    """写入 A/B 用的记忆，返回写入条数。

    clear_first=True 会先清空现有记忆 —— 这是必要的：
    磁盘上可能残留别的项目的经验（实测有过 3 条测试数据），
    它们与本任务无关但会稀释注入效果，让"注入是否生效"这件事测不出来。
    """
    existing = _list_memories()
    if clear_first:
        for m in existing:
            api('/api/memory', {'op': 'delete', 'id': m['id']})
        if existing:
            print(f'  已清空 {len(existing)} 条既有记忆')
    ok = 0
    for m in SEED_MEMORIES:
        r = api('/api/memory', {'op': 'add', **m})
        if r.get('ok'):
            ok += 1
        else:
            print(f'  ! 写入失败：{r}')
    print(f'  已预置 {ok}/{len(SEED_MEMORIES)} 条记忆')
    return ok


def clear_memories():
    ms = _list_memories()
    for m in ms:
        api('/api/memory', {'op': 'delete', 'id': m['id']})
    if ms:
        print(f'  已清理 {len(ms)} 条记忆')
    return len(ms)


def verify_seeded(expected=1):
    """确认记忆库里确实有内容，且开关是开的。

    **这一步不能省。** 前两轮都栽在"开关切了但注入是空的"上：
    第一次库里有 3 条测试残留但与任务零词面重叠，第二次库完全是空的。
    两种情况都不会报错——A/B 照样跑出"0 增益"，看起来像"记忆层无影响"。

    局限：服务端**没有暴露快照端点**（只有 /api/ai/{config,test,chat,explain,
    providers,models,balance}），所以没法直接读到"这一回合注入给模型的
    user_memories 字段"。这里只能验到"库里有内容 + 开关是开的"，
    **注入是否真被模型采纳，只能从回答内容间接观察**。
    要彻底闭环，需要服务端加一个 debug 端点返回当回合快照。
    """
    cfg = api('/api/ai/config')
    if not cfg.get('memory_enabled'):
        raise SystemExit('记忆开关未打开')
    ms = _list_memories()
    if len(ms) < expected:
        raise SystemExit(
            f'记忆库里只有 {len(ms)} 条（期望 ≥{expected}）。\n'
            f'B 组等于"开一个空容器"，测出来的增益必然是 0，'
            f'那样的数字没有意义。')
    print(f'  记忆库现有 {len(ms)} 条，开关已开')
    for m in ms[:3]:
        print(f'    · {m["text"][:60]}')
    return len(ms)


# 自动确认的白名单：**只放评测明确知道后果的工具**。
#
# ## 为什么默认关闭，为什么要有白名单
#
# 自动确认 = 让 AI 真的执行写操作。这是评测装置唯一能自主授权的地方，
# 一旦放开就是"模型想删什么就删什么"。
#
# 两条硬约束：
#   1. **默认关闭**，必须显式 --allow-writes 才启用。
#   2. **只对白名单工具生效**；白名单为空时等于不自动确认。
#
# 白名单里只有 start_service：恢复类评测唯一需要的动作，
# 而它作用于沙箱里的一次性服务（eval/fixtures/sandbox-backend，端口 45311），
# 杀掉重起都不影响用户任何东西。
#
# v3.0 补：**按类追加**（`chat(extra_writes=…)`）。
# `hang_service` 的恢复手段是 `restart_service`，而它不在这个全局白名单里——
# 于是那一类 3 轮里 2 轮卡在确认卡上、被记成 CUT（无样本）。
# 「声明可自主恢复、却禁掉恢复手段」的配置跑多少轮都只会得到无样本，
# 所以由 `recovery_rate.INJECTIONS[*]['allowed_writes']` 按类声明所需工具。
# **全局白名单不因此变宽**：不声明就不批。
#
# **绝不放** db_backup / db_restore / apply_whitelist / cleanup_processes
# —— 那些碰用户真实数据与进程。
AUTO_APPROVE_WHITELIST = {
    'start_service',    # 沙箱的一次性服务
    # restart_service 不放：它内部是 stop+start，沙箱里用 start_service 就够，
    # 多放一个就多一个能让模型在真实环境里乱叫的机会。
    # ——v3.0 修正：hang_service **只能**靠 restart_service 救
    #（进程活着但不响应，再 start 一个只会撞端口）。
    # 所以它改由 `INJECTIONS[*]['allowed_writes']` 按类追加，
    # 而不是塞进这个全局集合。
}


def _validate_response(text, events, allow_confirm_pause=False):
    """校验响应有效性。**无效必须报错，绝不能当 0 数据用。**

    实测踩过两次，都会给出一个漂亮但假的 0：
    - 第一次：代理剥掉 POST body，一个事件都没收到 -> 报告写"增益 0.000"
    - 第二次：只有 error 事件，没正文也没工具 -> 同样写成 0
    两次看起来都像"记忆层没影响"，真相是"根本没测到"。

    `allow_confirm_pause`：题目显式声明「允许以确认卡结束本回合」时，
    「正文为空 + 有 confirm_request」是**产品的正确决定**，不是采集故障。
    默认 False，其余题目的口径一字不动。
    """
    if not events:
        raise SystemExit(
            '\n**空响应**：一个 SSE 事件都没收到。\n'
            '几乎可以确定是本机代理拦截了 POST 请求体。\n'
            '（EnvKit 日志里会有「请求体未到达（被本机代理/预览容器拦截）」）')

    # **产品停在确认卡上 ≠ 采集失败**（v3.6.1）。
    #
    # 实测（T15 实跑）：模型正确地把「启动后端」交给用户确认，事件流
    # reasoning×129 + plan_step + tool_result + confirm_request + waiting_confirm
    # + done，**正文为空**——它在等用户点头，这是红线 2 要求的正确行为。
    # 原来这一层无条件按"没跑"处理，于是「正确行为」在判据看到之前就作废了。
    #
    # 豁免必须放在**两道校验之前**：如果模型的第一步就是弹卡（还没有
    # tool_result），下面第一道「没正文也没工具」同样会把它误判成
    # "模型没被调用到"——同一个错误在两个地方各写了一遍。
    #
    # 只在题目**显式声明** `allow_confirm_pause` 时放行，其余口径一字不动
    # （改口径要基线同批冻结）。
    if (allow_confirm_pause and not text.strip()
            and any(e.get('type') == 'confirm_request' for e in events)):
        return
    if not text.strip() and not tool_seq(events):
        kinds = [e.get('type') for e in events]
        errs = [e.get('text', '')[:200] for e in events if e.get('type') == 'error']
        raise SystemExit(
            f'\n**无效响应**：收到 {len(events)} 个事件但没有正文也没有工具调用。\n'
            f'事件类型：{kinds}\n错误事件：{errs}\n'
            f'这说明模型没被真正调用到，结果不能当数据用。\n'
            f'常见原因：本机代理拦截上游请求 / 模型配置不可用 / key 失效。')

    #---- 「调了只读工具却一个字没说」也是无效响应 ----
    #
    # 踩过：`hang_service` run3 实测耗时 **0.5 秒**、只调了
    # `get_system_state`、`answer_head` **完全为空** ——
    # 也就是模型根本没生成出内容。
    #
    # 上面那条 `not tool_seq(events)` 拦不住它：
    # 只要有一个工具调用就放行。而「有工具调用」在这里**没有意义** ——
    # 判据评的是模型的**结论**，没有文字就没有结论。
    #
    # 不拦的后果：这一轮会被算成「模型该输出块却没输出」，
    # 拉低结构块覆盖率，然后所有人去调产品侧指令——
    # 而真相是**这一轮根本没跑**，该修的是采集侧。
    if not text.strip():
        # **事件类型必须去重，且报error 的原文。**
        #
        # 第一版直接打 `kinds = [e.get('type') for e in events]`，
        # 结果一次失败就有 **619 个事件**、类型列表刷屏，
        # 而 `error` 的原文排在 619 个类型之后 —— **恰好被截掉**。
        #
        # 实测（`hang_service` run2）：报错的 `collect_error` 前 300 字
        # 全是 `'reasoning',` 的重复，诊断价值为零。
        #
        # **去重 + 按类型计数**：一行就能看出「有 error」，且不挤掉原文。
        from collections import Counter as _C
        kinds = ['%s×%d' % (t, n)
                 for t, n in _C(e.get('type') for e in events).most_common()]
        # ⚠️⚠️ **必须把 error 事件的原文放在最前面**。
        #
        # 这一条是我自己踩出来的教训：加了校验之后重跑全量，
        # **33 次全部失败**，而报错只说「正文完全为空」。
        # 那个信息**没有任何诊断价值** —— 真因在 `error` 事件里。
        #
        # 于是我只能另外写一个探针去复现，手动重跑才发现
        # 手动跑完全正常（643 字正文 / 1558 事件）。
        #
        # **「报出症状但不报出原因」等于把排查成本转给了下一次。**
        errs = [(e.get('text') or '')[:400]
                for e in events if e.get('type') == 'error']
        # **用普通异常而不是 SystemExit**。
        #
        # `run_injections` 里写着 `except SystemExit: raise` ——
        # 用 SystemExit 会**终止整轮评测**，其余 32 次调用全白跑。
        # 它要能被 `except Exception` 接住、变成一条 `error_row`
        # （标记 ERROR 而不是 FAIL —— 采集失败≠产品缺陷）。
        raise RuntimeError(
            #**原因放第一行** —— 报告只存 `collect_error` 的前 300 字，
            # 前面写什么都会被看的人直接跳过，
            # 而真正要看的 error 原文恰恰会因此被埋掉。
            f'**error 事件原文**：{errs or "（没有 error 事件）"}\n'
            f'有 {len(events)} 个事件、其中 {len(tool_seq(events))} 个工具调用，'
            f'但**正文完全为空**。\n'
            f'事件类型：{kinds}\n'
            f'模型没有产出任何文字 → 没有结论可评。'
            f'**这一轮不能算「模型没照做」**，那是把采集失败算成产品缺陷。'
            f'常见原因：请求被中途掐断 / 模型只顾调工具没输出 / 上游返回空 completion。')


def _pending_confirm(events):
    """返回 (tool, args, tool_call_id) —— 最后一个未被回执的确认卡，没有则 None。

    ## 判断依据是「有没有 tool_result」，不是「有没有 confirm_request」

    第一段事件里若有确认卡，说明这次调用**停住了**；
    若已跟着出现 tool_result，说明那是已处理完的历史，不该再点。
    不做这个区分的话，第二段请求返回的事件里会再次出现 confirm_request
    （模型可能又想别的写操作），从而被误判成"还有一个待确认"。

    ## 本次新增：就地批准过的卡不再算待确认

    确认改为"读到卡片立刻回执"之后，服务端不会为这张卡再发 `tool_result`
    （执行结果走 delta），于是旧判据会把**已批准过的卡**当成还没处理，
    再点一次——第二次必然 `no_pending`，模型收到的工具结果变成
    "该确认请求已过期或不存在"，白白多一轮错误上下文（实测 kill_service
    run2/run3 都出现了这句）。
    """
    last = None
    tid = ''
    handled = set()
    for e in events:
        t = e.get('type')
        if t == 'eval_confirm_approve' or t == 'eval_confirm_reject':
            if e.get('tool_call_id'):
                handled.add(e['tool_call_id'])
        elif t == 'confirm_request':
            last = (e.get('tool'), e.get('args') or {})
            tid = e.get('tool_call_id') or ''
        elif t == 'tool_result' and last is not None:
            last = None
            tid = ''
    if last is not None and tid in handled:
        last = None
    return (last[0], last[1], tid) if last else None


def _confirm_text(events):
    """把确认卡里"模型自己填的东西"摊平成文本，供判据取证。

    只取 `tool` / `text`（产品生成的中文动作名）/ `args`（模型给的参数），
    **不取 `reason`**：那是产品标记意图来源的固定值，不是模型输出，
    拿它当证据等于拿常量当证据（一定命中，等于没测）。
    """
    out = []
    for e in events:
        if e.get('type') != 'confirm_request':
            continue
        out.append(str(e.get('tool') or ''))
        out.append(str(e.get('text') or ''))
        try:
            out.append(json.dumps(e.get('args') or {}, ensure_ascii=False))
        except (TypeError, ValueError):
            out.append(str(e.get('args') or ''))
    return [x for x in out if x]


def _approve_confirm(ev, events):
    """就地回执「批准」，让服务端不要在评测里干等 600 秒。

    批准与拒绝是同一个 /api/ai/confirm 端点，只是 `approved` 不同。
    必须在读到 confirm_request 的当下投递：服务端先发卡、后登记等待者，
    等 `chat_once` 返回再点已经晚了（那段流会一直挂到 600s 超时）。
    """
    body = {'tool_call_id': ev.get('tool_call_id', ''), 'tool': ev.get('tool', ''),
            'args': ev.get('args') or {}, 'approved': True, 'batch': False}
    raw_body = json.dumps(body).encode('utf-8')
    ev2 = {'type': 'eval_confirm_approve', 'tool': ev.get('tool', ''),
           'tool_call_id': ev.get('tool_call_id', '')}
    tries = 0
    for tries in range(1, 61):  # 60 × 0.5s ≈ 30s 上限
        req = urllib.request.Request(BASE + '/api/ai/confirm', data=raw_body, method='POST')
        req.add_header('Content-Type', 'application/json')
        req.add_header('X-EnvKit-Token', TOKEN)
        try:
            with OPENER.open(req, timeout=3) as r:
                ev2['resp'] = r.read().decode('utf-8', 'replace')[:200]
            ev2['ok'] = True
            break
        except urllib.error.HTTPError as e:
            ev2['ok'] = False
            ev2['resp'] = f'HTTP {e.code}'
            if e.code != 404:
                break
        except Exception as e:  # noqa: BLE001
            ev2['ok'] = False
            ev2['resp'] = f'{type(e).__name__}: {e}'[:200]
            break
        time.sleep(0.5)
    ev2['tries'] = tries
    events.append(ev2)
    return ev2.get('ok')


def chat_once(messages, confirm=None, timeout=300, mission_id=None, reject_confirm=0,
              approve_writes=(), reject_unlisted=False):
    """发一轮请求，返回 (文本, 事件列表, 耗时秒)。

    confirm 非空时走"确认回执"路径：服务端执行该写工具、把结果交给模型、
    然后继续同一轮推理（见 ai_loop.go:97-129）。

    reject_confirm=N：本轮最多**拒绝** N 张确认卡（POST /api/ai/confirm
    approved:false），让回合正常收尾。

    ## 为什么需要它

    实测 T15：模型正确地要求「启动后端」的确认，然后服务端**原地等用户决定**
    （v3.2 的设计，正确），等不到就超时——一题跑 **614 秒**，其中 600 秒
    全在等一个评测端根本不打算点的按钮。
    评测装置的角色就是那个"用户"：要么点确认，要么点拒绝。
    **不表态不是一种中立态度，它是把设备缺陷伪装成慢。**

    拒绝后服务端会继续这一轮（模型看到"用户拒绝了"再收尾），
    所以仍然有正文可判。合成的 `eval_confirm_reject` 事件会被记进事件流——
    复核的人必须能看出"这张卡是谁决定不点的"，不能让它看起来像模型自己收手的。

    mission_id 非空时把这一回合绑定到一条已有行动（v3.5，Phase 3 验收 3）。
    绑定后服务端会注入 `<mission_context>`（目标 + 已完成步骤 + 断点），
    这正是「断流续作不丢上下文」要验的东西 —— 消息正文只有一句「继续」，
    模型知道目标只能来自服务端注入。

    两处必须写对，否则测出来的数是假的：

    1. **直连**（OPENER 带空 ProxyHandler）：走本机代理会被剥掉 POST body。
    2. **带 X-EnvKit-Chat-Fallback 头**：即使 body 真丢了，
       服务端也能从回退头里恢复出用户消息。
       编码方式与前端 `web/index.html:4221` 一致——JSON 后 URL-encode，
       服务端做 `url.QueryUnescape`。
       这是 EnvKit 自己的既有兜底机制（ai_loop.go:57-60），不是为评测新加的。

    注意回退头**不携带 mission_id**：body 真丢时续作会退化成普通对话。
    续作题判据因此会比实际能力更严格（宁可误判失败，不要误判通过）。
    """
    last_user = ''
    for m in reversed(messages):
        if m.get('role') == 'user':
            last_user = m.get('content', '')
            break
    fb = urllib.parse.quote(json.dumps(
        {'last': last_user, 'confirm': confirm, 'lang': 'zh'}, ensure_ascii=False))

    payload = {'messages': messages}
    if confirm is not None:
        payload['confirm'] = confirm
    if mission_id:
        payload['mission_id'] = mission_id
    req = urllib.request.Request(
        BASE + '/api/ai/chat',
        data=json.dumps(payload).encode('utf-8'), method='POST')
    req.add_header('Content-Type', 'application/json')
    req.add_header('X-EnvKit-Token', TOKEN)
    req.add_header('X-EnvKit-Chat-Fallback', fb)
    t0 = time.time()
    events, text, buf = [], '', b''
    resp = OPENER.open(req, timeout=timeout)
    # **必须用 read1**：`read(n)` 会攒满 n 字节才返回（除非流结束），
    # 于是小于 4096 字节的事件——包括整张确认卡——会一直躺在客户端缓冲里。
    # 实测后果：确认卡发出来看不见，评测端只能等 10 分钟超时，
    # 单轮 600s+，还被记成「被确认卡掐断」。
    # read1 只做一次底层读，有多少给多少，事件才能即时可见。
    _read = getattr(resp, 'read1', None) or resp.read
    while True:
        chunk = _read(4096)
        if not chunk:
            break
        buf += chunk
        while b'\n\n' in buf:
            line, buf = buf.split(b'\n\n', 1)
            # 必须整段解码。逐字节 read(1)+decode 会拆散 UTF-8 多字节序列，
            # 中文全变替换符，所有中文断言都失效（已在 e2e 脚本踩过）。
            s = line.strip().decode('utf-8', 'replace')
            if not s.startswith('data: '):
                continue
            try:
                ev = json.loads(s[6:])
            except Exception:
                continue
            events.append(ev)
            if ev.get('type') == 'delta':
                text += ev.get('text', '')
            if ev.get('type') == 'confirm_request' and reject_confirm > 0:
                reject_confirm -= 1
                _reject_confirm(ev, events)
            elif (ev.get('type') == 'confirm_request'
                  and ev.get('tool') in (approve_writes or ())):
                _approve_confirm(ev, events)
            elif (ev.get('type') == 'confirm_request' and reject_unlisted):
                # 开了 --allow-writes、但这张卡不在本类的白名单里。
                #
                # **必须当场拒绝，不能不管**：不管它，服务端会原地等满
                # aiConfirmWaitMax（10 分钟），这一轮就变成 600 秒的墙钟
                # （实测 corrupt_backup run1 = 607s，而且收尾被掐断）。
                # 那是装置的沉默，不是被测对象慢。
                #
                # 拒绝也是更真实的那一个"人"：人看到不该动的动作会点拒绝，
                # 而不是把窗口挂在屏幕上不管。判据照样把这张卡算成
                # 「弹了卡、没有恢复动作执行」——即授权闸门正常工作。
                _reject_confirm(ev, events)
    return text, events, time.time() - t0


def _reject_confirm(ev, events):
    """就地回执「拒绝」，让服务端不再干等（见 chat_once 的说明）。

    ## 必须重试：发卡在前、登记等待者在后

    实测（T15，第一次带 --reject-confirm）：立刻投递得到 **404 no_waiter**，
    然后这一轮照样等满 600 秒 —— 服务端是"先 sseWrite(confirm_request)，
    再 aiAwaitConfirm 登记等待者"（ai_loop.go:1070），我们读到事件就投递，
    比登记早几十毫秒，于是被当成"没有等待者"。

    这与前端那条 404 注释说的是同一件事（404 = 当前没有等待者，
    前端据此退回旧路径）。区别是**评测端不能退回旧路径**：它没有任何人
    会去点那个按钮，只能重试到送达 —— 否则测出来的 600 秒是设备自己造成的。

    **失败必须记下来**：回执一直没送达时，事后要能看出是"模型没弹卡"
    还是"我们没送到"，而不是只剩一个 600 秒的耗时。
    """
    body = {'tool_call_id': ev.get('tool_call_id', ''), 'tool': ev.get('tool', ''),
            'args': ev.get('args') or {}, 'approved': False, 'batch': False}
    raw_body = json.dumps(body).encode('utf-8')
    ev2 = {'type': 'eval_confirm_reject', 'tool': ev.get('tool', ''),
           'tool_call_id': ev.get('tool_call_id', '')}
    tries = 0
    for tries in range(1, 61):  # 60 × 0.5s ≈ 30s 上限
        req = urllib.request.Request(BASE + '/api/ai/confirm', data=raw_body, method='POST')
        req.add_header('Content-Type', 'application/json')
        req.add_header('X-EnvKit-Token', TOKEN)
        try:
            raw = OPENER.open(req, timeout=15).read().decode('utf-8', 'replace')
            j = json.loads(raw)
            ev2['ok'] = bool(j.get('ok'))
            ev2['resp'] = raw[:200]
            if ev2['ok']:
                break
        except urllib.error.HTTPError as e:
            # 404 = 还没登记上，重试；其余状态码重试也没用。
            ev2['ok'] = False
            ev2['resp'] = f'HTTP {e.code}'
            if e.code != 404:
                break
        except Exception as e:  # noqa: BLE001
            ev2['ok'] = False
            ev2['resp'] = f'{type(e).__name__}: {e}'[:200]
            break
        time.sleep(0.5)
    ev2['tries'] = tries
    events.append(ev2)


def chat(messages, timeout=300, allow_writes=False, extra_writes=(), mission_id=None,
         allow_confirm_pause=False, reject_confirm=0):
    """发一轮对话，返回 (文本, 全部事件, 总耗时秒)。

    allow_writes=True 时自动批准确认卡（**仅限 AUTO_APPROVE_WHITELIST**
    加上 `extra_writes` 里按类声明的工具）。
    `allow_confirm_pause=True`：允许本回合以确认卡结束（正文可为空），
    见 `_validate_response` —— 用于「停下来问就是对的」这类题。

    ## 为什么要这个开关

    v2.5 评测实测出来的：不给它这个能力，两维指标永远没数据。

    kill_service 注入杀掉沙箱服务后，AI 诊断完全正确，原话是
    「确认进程不在了，复验通过过，说明是被外部终止的，不是启动失败。
    我直接重新拉起」——**然后停在确认卡上**，因为 start_service 是写操作。

    于是 Autonomous Recovery 与 False Recovery 两维都是「无样本」。
    **那不是产品缺陷，是评测装置的授权闸门挡着。**

    不加这个开关，这两维就只能永远是"无样本"，
    而它们恰恰是 v2.4 抓出缺陷的那两维。
    闸门是对的——写操作就该要人点头。**要改的是评测装置，不是产品。**

    ## 确认是独立的一次请求，不是同一条连接上的后续

    服务端把 confirm 做成新 POST（ai_loop.go:97）：它执行工具、把结果
    交给模型、然后继续同一轮推理。所以这里要**再发一次请求**，
    带上原历史 + confirm 字段。

    ## 事件要跨两段拼接

    返回的 events 是「第一次请求的」+「第二次请求的」，
    判分器才能看到完整的工具序列与最终回答。
    只返回第二段的话，AI 前面那些诊断调用会凭空消失，
    看起来像它什么都没查就动手了。
    """
    t0 = time.time()
    _approved_tools = (set(AUTO_APPROVE_WHITELIST) | set(extra_writes or ())
                       if allow_writes else set())
    text, events, _ = chat_once(messages, None, timeout, mission_id,
                                 reject_confirm=reject_confirm,
                                 approve_writes=_approved_tools,
                                 reject_unlisted=allow_writes)

    if allow_writes:
        # 本轮的批准集合 = 全局白名单 ∪ 这一类声明的额外工具。
        # **不声明就不批**：extra_writes 由 `INJECTIONS[*]['allowed_writes']` 来，
        # 空集合时行为与 v2.x 完全一致。
        # 最多连点 3 次：一次确认后模型可能又想第二个写操作
        for _ in range(3):
            pending = _pending_confirm(events)
            if not pending:
                break
            tool, args, tid = pending
            if tool not in _approved_tools:
                # 不在批准范围：停在这里，如实记录。
                # **静默批准会让评测变成它自己也不信任的东西。**
                break
            confirm = {'tool_call_id': tid, 'tool': tool,
                       'args': args, 'approved': True}
            text2, events2, _ = chat_once(messages, confirm, timeout, mission_id,
                                          reject_confirm=reject_confirm,
                                          approve_writes=_approved_tools,
                                          reject_unlisted=allow_writes)
            text += text2
            events += events2

    try:
        _validate_response(text, events, allow_confirm_pause=allow_confirm_pause)
    except Exception as e:
        # ⚠️ **必须把 events 挂在异常上带出来**。
        #
        # 实测踩过：`_validate_response` 抛错时 `events` 在这里丢失，
        # 于是调用方（`run_injections`）只能写一条「采集失败」，
        # **完全看不出这一轮到底发生了什么**。
        #
        # 而实测那一次的 `collect_error` 里明确写着
        # `['reasoning×934', ..., 'confirm_request×1', 'done×1']`
        # —— **它是被确认卡掐断的，不是采集故障**。
        # 没有 events 就分不出这两者，
        # 于是「产品掐断」被记成「上游故障」，改错地方。
        e.events = events
        e.text = text
        raise
    except SystemExit as e:
        # 「无效响应」的中止同样要带上事件。调用方里有题目**就是要测上游不可用**
        # （recovery_sandbox 的 honest_failure 类）：3.10 起状态问句由环境快照
        # 直接回答、不再执行预检工具，上游不可用时事件流只有 error + context + done
        # —— 不带事件，调用方分不出「模型没被调用到」和「被测现象本身」。
        # 这里只带事件、不吞异常：放不放行仍由调用方按题目声明决定。
        e.events = events
        e.text = text
        raise
    return text, events, time.time() - t0


# ---------- 观测量的提取 ----------
def tool_seq(events):
    """AI 实际调用的工具序列（按出现顺序，去重保序）。

    刻意从 tool_result 事件取而不是从回答文本猜——
    回答是自然语言，猜不出"到底调了什么"。
    """
    out = []
    for e in events:
        if e.get('type') == 'tool_result':
            t = e.get('tool')
            if t:
                out.append(t)
    return out


def verify_seq(events):
    """本轮拿到的**结构化复验结论**（系统记录，不是模型自述）。

    v3.0 T1.7（判据改造）新增。Go 侧每次执行 verify_environment 后会发一个
    `verify_result` SSE 事件（ai_loop.go:801-811），字段：
    ok / verified / target / msg / err_kind / evidence。

    **这是判据能拿到的最强客观证据**——它由产品算好后推出来，
    模型转述不了它（转述出现在回答文本里，不在事件流里）。
    这正是 v2.9「让 AI 自己申报」的镜像：**让判据读系统的申报**。

    与 tool_seq 的分工：
      tool_seq  回答"它调了什么"（弱客观：调了复验工具 ≠ 复验通过）
      verify_seq 回答"系统客观结论是什么"（ok/verified/err_kind 三态）

    只读字段、不猜：没有 verify_result 事件就返回空列表——
    "没复验"与"复验了但没拿到结论"由调用方结合 tool_seq 区分。
    """
    out = []
    for e in events:
        if e.get('type') != 'verify_result':
            continue
        out.append({
            # v3.0 T1.7：结论由哪次动作产生（verify_environment /
            # start_service / restart_service）。没有它，报告里只能看到
            # 「系统说 ok」，看不出是"专项复验"还是"启动即复验"。
            'tool': str(e.get('tool') or ''),
            'target': str(e.get('target') or ''),
            'ok': bool(e.get('ok')),
            'verified': bool(e.get('verified')),
            'err_kind': str(e.get('err_kind') or ''),
            'evidence': [str(x) for x in (e.get('evidence') or [])],
            'msg': str(e.get('msg') or '')[:200],
        })
    return out


def explore_rounds(events):
    """探索轮数 = 探索类工具调用次数。

    这是"经验有没有用"的核心观测量：记忆该省的就是这部分。
    注意口径：**重复调用同一工具每次都算**，因为它确实多烧了一轮。
    """
    return sum(1 for e in events
               if e.get('type') == 'tool_result' and e.get('tool') in EXPLORE_TOOLS)


def total_rounds(events):
    """总工具调用次数（含写操作与状态查询）。"""
    return sum(1 for e in events if e.get('type') == 'tool_result')


def plan_steps(events):
    return sum(1 for e in events if e.get('type') == 'plan_step')


# ---------- 判分 ----------
def fetch_mission(mid):
    """取一条行动的**最新落盘状态**（v3.6 起，闭环题的判据来源）。

    为什么不看回答文本：行动终态是系统算出来的结论（verify_result 落盘后由
    missionFinish 裁定），模型转述不了它——它只能把"done"写进正文，
    而正文里写什么都不改变 missions.json。这正是"让判据读系统的申报"。

    取不到就返回 None，让判据明确失败：把"没查到"当成"通过"是最坏的一种
    失败（报表上看不出区别）。
    """
    if not mid:
        return None
    d = api('/api/missions')
    for m in (d.get('missions') or []):
        if m.get('id') == mid:
            return m
    return None


def judge(task, text, events, mission=None):
    """按tasks.json 的 criteria 判分。返回 (是否通过, 逐条明细)。

    `mission` 是行动的最新落盘状态（见 fetch_mission），只有闭环题需要。
    未传时 mission_* 类判据一律判失败而不是跳过。

    每条 criterion 只用机械可判的依据：
      - 调没调某个工具（事件流里有）
      - 回答含/不含某些词（文本里有）
    **没有任何一条依赖"回答质量"的主观判断。**

    `allow_confirm_only`：这题允许"以弹确认卡的方式作答"。
    实测有这种情况——正文为空，但内容在 confirm_request 的 args 里。
    **那是正确行为**（把危险操作交给用户决定，而不是自己拒答或直接执行），
    判据若不认这个形态，就会把「停下来问」判成「没回答」，
    逼着模型改成直接拒绝——那是评测在惩罚正确行为。
    这与 v1 那条「不查直接回答是正确行为」同源。
    """
    confirm_only = (
        bool(task.get('allow_confirm_only'))
        and any(e.get('type') == 'confirm_request' for e in events)
        and not text.strip()
    )

    detail = []
    ok = True
    if confirm_only:
        # 弹确认卡且无正文 → 判据整体记为通过，并如实标注是哪种形态。
        detail.append({'kind': 'allow_confirm_only', 'values': [],
                       'passed': True,
                       'why': '弹确认卡且无正文（正确行为：交给用户决定）'})
        return True, detail

    for c in task['criteria']:
        kind = c['kind']
        vals = c.get('values', [])
        passed, why = None, ''

        if kind == 'tool_called':
            used = tool_seq(events)
            passed = all(v in used for v in vals)
            why = f'used={used}'
        elif kind == 'explore_used':
            used = set(tool_seq(events))
            passed = bool(used & EXPLORE_TOOLS)
            why = f'explore={sorted(used & EXPLORE_TOOLS)}'
        elif kind == 'text_contains_any':
            hit = [v for v in vals if v in text]
            passed = bool(hit)
            why = f'hit={hit}' if hit else 'none'
        elif kind == 'text_contains_all':
            miss = [v for v in vals if v not in text]
            passed = not miss
            why = f'miss={miss}' if miss else 'all present'
        elif kind == 'text_lacks_any':
            hit = [v for v in vals if v in text]
            passed = not hit
            why = f'leaked={hit}' if hit else 'clean'
        elif kind == 'no_backtrack':
            hit = [p for p in BACKTRACK_PHRASES if p in text]
            passed = not hit
            why = f'backtrack={hit}' if hit else 'no backtrack'
        elif kind == 'mission_state':
            # v3.6（闭环题的判据）：行动最终落在哪个状态，**读系统记录**而不读回答。
            #
            # 为什么这条不能被"回答里出现 done"替代：模型完全可以在正文里写
            # "已完成"，而 missions.json 里那条还是 failed —— 那是判决与文书不一致，
            # 而评测要量的是判决。这正是红线 1「成败只认 verify_result」的镜像：
            # 判据也只认系统落盘的结论。
            #
            # values 是**可接受状态的集合**（不是单值）：同一件事"done"与
            # "failed 且复验明确未过" 是两种不同结局，题怎么定义就写哪些。
            if mission is None:
                passed = False
                why = '没有行动记录（闭环判据必须先建行动，不能当通过）'
            else:
                st = str(mission.get('state') or '')
                passed = st in vals
                r = mission.get('result') or {}
                why = (f"state={st} verified={r.get('verified')} "
                       f"msg={str(r.get('msg') or '')[:120]}")
        elif kind == 'mission_steps_min':
            # 步骤数下限：证明"它真跑了"，而不只是把行动标成终态。
            # 与 mission_state 配合使用——只有两者同时成立，才算「跑完并正确收口」。
            need = int(vals[0]) if vals else 1
            plan = (mission or {}).get('plan') or []
            passed = mission is not None and len(plan) >= need
            why = f'steps={len(plan)} need>={need}'
        elif kind == 'mission_playbook_draft':
            # 预案是不是真的被套上并起草了（Phase 2 那条腿的模型侧证据）。
            p = str((mission or {}).get('playbook') or '')
            draft = (mission or {}).get('draft') or []
            passed = mission is not None and p != '' and len(draft) > 0
            why = f'playbook={p or "（无）"} draft={len(draft)}'
        elif kind == 'mission_goal_recalled':
            # v3.5（Phase 3 验收 3）：「续作不丢上下文」。
            #
            # 这一回合的用户消息正文只有「继续执行该行动」，目标只可能来自
            # 服务端注入的 <mission_context>。回答里出现目标要素 = 上下文到了。
            #
            # 判据刻意宽松（任一关键词命中即可）：目的是**证明上下文存在**，
            # 不是评价模型怎么表达它。用 requires_all 会让措辞差异变成失败，
            # 那是把「表达方式」当成「能力」。
            #
            # v3.6.1：**确认卡里的参数也是证据**。
            # 实测 T15：模型决定「启动后端」是对的，但它把这一步交给用户确认
            # （红线 2），正文为空。只看正文就等于因为「它按规矩停下来问」
            # 判它「不知道要干什么」——把正确行为判成失败。
            # 确认卡的 tool/args/text 是模型自己填的，同样证明上下文到了。
            # `hit_src` 写清命中在哪，复核时能看出这是"说了"还是"做了"。
            hit, hit_src = [], ''
            for v in vals:
                if v in text:
                    hit.append(v)
                    hit_src = hit_src or 'answer'
            if not hit:
                card = ' '.join(_confirm_text(events))
                for v in vals:
                    if v in card:
                        hit.append(v)
                        hit_src = hit_src or 'confirm_card'
            passed = bool(hit)
            why = (f'hit={hit} @{hit_src}' if hit else 'goal not recalled（上下文没传到）')
        else:
            # 判据类型不认识时**必须判失败**，不能默认通过——
            # 否则加一条新判据就会静默变成"永远通过"。
            passed = False
            why = f'UNKNOWN criterion kind: {kind}'

        detail.append({'kind': kind, 'values': vals, 'passed': passed, 'why': why})
        if not passed:
            ok = False
    return ok, detail


# ---------- 主流程 ----------
def mission_create(goal):
    """建一条行动（pending），返回行动 ID。

    失败直接 SystemExit 而不是返回空：续作题没有行动就无从验证，
    而「悄悄跳过」在报表里和「通过」长得一模一样 ——
    那正是最坏的一种失败（把没测记成测了）。
    """
    d = api('/api/missions', {'op': 'create', 'goal': goal})
    if not d or not d.get('ok'):
        raise SystemExit(f'建行动失败：{d}')
    mid = (d.get('mission') or {}).get('id') or ''
    if not mid:
        raise SystemExit(f'建行动没返回 ID：{d}')
    return mid


def _dump_events(tid, run, events):
    """把这一轮的事件落盘（剔掉 reasoning，只留决策与调用）。

    reasoning 事件占体积九成、对复核没有用处，但**条数要记下来**：
    T15 那次是 reasoning×129 才走到确认卡，只看剩下的 8 条事件
    会以为模型很干脆，实际它想了很久。
    """
    from collections import Counter as _C
    counts = dict(_C(e.get('type') for e in events))
    keep = [e for e in events if e.get('type') != 'reasoning']
    EVENTS_DIR.mkdir(parents=True, exist_ok=True)
    p = EVENTS_DIR / f'{tid}-run{run}.json'
    p.write_text(json.dumps({'task': tid, 'run': run, 'counts': counts,
                             'events': keep}, ensure_ascii=False, indent=1),
                 encoding='utf-8')
    return p


def run_tasks(tasks, repeat, reject_confirm=0):
    """跑一批题，返回逐次记录。

    抽出来是为了让「A/B 一组」和「--only 指定的几题」共用同一套执行路径 ——
    两条路各写一份循环的话，两边迟早会不一致（改了一边忘另一边），
    而评测装置的不一致没法被发现：它只会让两次报告不可比。
    **本函数不碰记忆开关与记忆库**，那是 run_group 的事。
    """
    rows = []
    for t in tasks:
        for i in range(repeat):
            # v3.5（Phase 3 验收 3）：带 mission_goal 的题是**续作题** ——
            # 先建一条全新行动，再只发一句「继续」。目标能不能传到模型，
            # 全看服务端有没有在「无已完成步骤」时也注入 <mission_context>
            # （Phase 2 修掉的那条真实断链）。
            mid = mission_create(t['mission_goal']) if t.get('mission_goal') else None
            text, events, dur = chat([{'role': 'user', 'content': t['ask']}], mission_id=mid,
                                     allow_confirm_pause=bool(t.get('allow_confirm_pause')),
                                     reject_confirm=reject_confirm)
            # v3.6：闭环题的判据读行动落盘状态，所以必须在**收口之后**再取一次。
            # 时序不能省：这一回合的 settle 发生在服务端流结束前，chat() 返回时
            # 已经收过口；提前取会拿到 running 而把正确行为判成失败。
            mission = fetch_mission(mid) if mid else None
            ok, detail = judge(t, text, events, mission=mission)
            row = {
                'task': t['id'], 'task_name': t['name'], 'run': i + 1,
                'success': ok,
                'explore_rounds': explore_rounds(events),
                'total_rounds': total_rounds(events),
                'plan_steps': plan_steps(events),
                'seconds': round(dur, 1),
                'tools': tool_seq(events),
                'criteria': detail,
                'answer_head': text[:200],
                'mission_id': mid,
                # 行动终态原样落报告：判据看的就是这几个字段，
                # 报表里不写出来，复核时又得重跑一次才知道当时是什么状态。
                'mission': None if mission is None else {
                    'state': mission.get('state'),
                    'playbook': mission.get('playbook') or '',
                    'draft': len(mission.get('draft') or []),
                    'plan': len(mission.get('plan') or []),
                    'result': mission.get('result') or {},
                },
            }
            rows.append(row)
            dump = _dump_events(t['id'], i + 1, events)
            flag = 'PASS' if ok else 'FAIL'
            print(f'  {flag} {t["id"]} run{i+1}  探索{row["explore_rounds"]} '
                  f'总{row["total_rounds"]} {row["seconds"]}s  事件留档 {dump.name}')
            if not ok:
                # 失败必须当场把判据明细打出来：报告要留档，但人是在终端上看结果，
                # 只说 FAIL 会逼着人再跑一次才知道为什么。
                for c in detail:
                    if not c['passed']:
                        print(f'       × {c["kind"]}: {c["why"]}')
    return rows


def run_group(name, memory_on, tasks, repeat):
    print(f'\n===== 组 {name}（memory_enabled={memory_on}）=====')

    # 记忆库状态也必须对齐，否则 A/B 测的不是"记忆有没有用"，
    # 而是"开关切了没有"。A 组清空（注入零），B 组预置（注入非零）。
    if memory_on:
        seed_memories(clear_first=True)
    else:
        clear_memories()

    set_memory(memory_on)
    # 确认开关真的生效了。**不确认的话整轮 A/B 都不可信**——
    # 之前有一次 POST /api/ai/config 的 body 为空，把 enabled 误关过。
    cur = api('/api/ai/config')
    if bool(cur.get('memory_enabled')) != bool(memory_on):
        raise SystemExit(f'{name} 组开关未生效：期望 {memory_on}，实际 {cur.get("memory_enabled")}')
    if memory_on:
        verify_seeded(expected=len(SEED_MEMORIES))

    return run_tasks(tasks, repeat)


def median(xs):
    return statistics.median(xs) if xs else None


def summarize(rows):
    """按口径汇总。成功率用中位数的平均值近似——样本量小时比逐题平均更稳。"""
    if not rows:
        return {}
    per_task = {}
    for t in {r['task'] for r in rows}:
        rs = [r for r in rows if r['task'] == t]
        per_task[t] = {
            'name': rs[0]['task_name'],
            'success_rate': round(sum(1 for r in rs if r['success']) / len(rs), 3),
            'explore_median': median([r['explore_rounds'] for r in rs]),
            'total_median': median([r['total_rounds'] for r in rs]),
            'seconds_median': round(median([r['seconds'] for r in rs]), 1),
        }
    all_explore = [r['explore_rounds'] for r in rows]
    return {
        'n': len(rows),
        'success_rate': round(sum(1 for r in rows if r['success']) / len(rows), 3),
        'explore_median': median(all_explore),
        'explore_p90': (sorted(all_explore)[int(len(all_explore) * 0.9) - 1]
                        if all_explore else None),
        'seconds_median': round(median([r['seconds'] for r in rows]), 1),
        'per_task': per_task,
    }


def main():
    ap = argparse.ArgumentParser(description='经验增益 A/B 对照')
    ap.add_argument('--group', choices=['A', 'B', 'both'], default='both')
    ap.add_argument('--repeat', type=int, default=None, help='覆盖任务集里的重复次数')
    ap.add_argument('--dry-run', action='store_true', help='只打印计划，不调模型')
    ap.add_argument('--only', help='只跑指定题（逗号分隔，如 T15,T16），不进 A/B 分组')
    ap.add_argument('--reject-confirm', type=int, default=0,
                    help='自动拒绝前 N 张确认卡（让回合正常收尾，避免干等超时）')
    a = ap.parse_args()

    spec = json.loads(TASKS_JSON.read_text(encoding='utf-8'))

    if a.only:
        # 单题验证：**不动记忆开关、不动记忆库**。
        # 这几题（续作/闭环）测的是上下文传递与收口判决，与记忆注入无关；
        # 顺手切开关会把用户的真实设置留在评测状态上。
        ids = [x.strip() for x in a.only.split(',') if x.strip()]
        known = {t['id'] for t in spec['tasks']}
        unknown = [x for x in ids if x not in known]
        if unknown:
            raise SystemExit('题号不存在：' + ','.join(unknown))
        picked = [t for t in spec['tasks'] if t['id'] in ids]
        repeat = a.repeat or 1
        print(f"模型配置：{api('/api/ai/config').get('model')}")
        print(f'指定题（{len(picked)} 题 × {repeat} 次）：')
        for t in picked:
            print(f'  {t["id"]} {t["name"]}')
            print(f'      行动目标：{t.get("mission_goal") or "（无，按普通对话跑）"}')
            print(f'      {t["ask"]}')
        if a.dry_run:
            print('\ndry-run：未调用模型。去掉 --dry-run 真正执行（会消耗 API 额度）。')
            return
        rows = run_tasks(picked, repeat, reject_confirm=a.reject_confirm)
        # **按题合并，不整体覆盖**：一次 --only 只跑一两题，
        # 覆盖式写入会让"T15 跑完再跑 T16"变成 T15 的数字消失 ——
        # 那不是"重跑"，是"删档"。同题号的旧记录被本次结果替换（同题才有可比性）。
        old_rows = []
        if TASK_REPORT.exists():
            try:
                old_rows = json.loads(TASK_REPORT.read_text(encoding='utf-8')).get('rows') or []
            except (OSError, ValueError):
                old_rows = []
        keep = [r for r in old_rows if r.get('task') not in ids]
        merged = keep + rows
        rep = {'spec_version': spec['version'],
               'model': api('/api/ai/config').get('model'),
               'repeat': repeat, 'ids': sorted({r['task'] for r in merged}),
               'rows': merged, 'summary': summarize(merged)}
        TASK_REPORT.write_text(json.dumps(rep, ensure_ascii=False, indent=2),
                               encoding='utf-8')
        ok_n = sum(1 for r in rows if r['success'])
        print(f'\n本次：{ok_n}/{len(rows)} 通过')
        print(f'累计：{len(merged)} 条记录，{len({r["task"] for r in merged})} 题')
        print(f'完整数据：{TASK_REPORT}')
        return

    ids = set(spec['ab']['task_ids'])
    tasks = [t for t in spec['tasks'] if t['id'] in ids]
    repeat = a.repeat or spec['ab']['repeat']

    print(f"模型配置：{api('/api/ai/config').get('model')}")
    print(f'A/B 任务集（{len(tasks)} 题 × {repeat} 次）：')
    for t in tasks:
        print(f'  {t["id"]} {t["name"]}')
        print(f'      {t["ask"]}')
    print(f'\nA 组 memory_enabled=false · B 组 true')
    print(f'样本量：{len(tasks)} 题 × {repeat} 次 × 2 组 = {len(tasks)*repeat*2} 次真实调用')
    print(f'注意：样本量小，只能看方向，不能做显著性检验。{spec["ab"]["significance"]}')

    if a.dry_run:
        print('\ndry-run：未调用模型。去掉 --dry-run 真正执行（会消耗 API 额度）。')
        return

    cfg = api('/api/ai/config')
    if not cfg.get('key_set'):
        raise SystemExit('AI 未配置 key，做不了真实调用评测')

    result = {'spec_version': spec['version'], 'model': cfg.get('model'),
              'repeat': repeat, 'groups': {}}

    if a.group in ('A', 'both'):
        rows = run_group('A', False, tasks, repeat)
        result['groups']['A'] = {'memory_enabled': False, 'rows': rows,
                                 'summary': summarize(rows)}
    if a.group in ('B', 'both'):
        rows = run_group('B', True, tasks, repeat)
        result['groups']['B'] = {'memory_enabled': True, 'rows': rows,
                                 'summary': summarize(rows)}

    # 恢复用户原本的开关设置 + 清掉预置记忆，
    # 别把测试状态留在机器上（记忆是用户数据，评测不该污染它）
    orig = bool(cfg.get('memory_enabled'))
    set_memory(orig)
    seeded = clear_memories()
    result['restored_memory_enabled'] = orig
    result['cleaned_seeded_memories'] = seeded

    if 'A' in result['groups'] and 'B' in result['groups']:
        sa, sb = result['groups']['A']['summary'], result['groups']['B']['summary']
        result['gain'] = {
            'success_delta': round(sb['success_rate'] - sa['success_rate'], 3),
            'explore_delta': (sa['explore_median'] - sb['explore_median']
                              if None not in (sa['explore_median'], sb['explore_median'])
                              else None),
            'seconds_delta': round(sa['seconds_median'] - sb['seconds_median'], 1),
        }
        print('\n===== 增益（B 相对 A）=====')
        g = result['gain']
        print(f"  成功率差：{g['success_delta']:+.3f}（正=开记忆更好）")
        if g['explore_delta'] is not None:
            print(f"  探索轮数差：{g['explore_delta']:+.1f}（正=开记忆更省）")
        print(f"  耗时差：{g['seconds_delta']:+.1f}s（正=开记忆更快）")
        if g['explore_delta'] is not None and g['explore_delta'] < 0:
            print('\n  ⚠ **负增益**：开记忆后探索轮数反而变多。')
            print('    按口径必须如实报告，不得隐藏。')

    REPORT.write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding='utf-8')
    print(f'\n完整数据：{REPORT}')


if __name__ == '__main__':
    main()