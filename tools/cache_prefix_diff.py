#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""cache_prefix_diff.py —— 上游请求前缀对比（3.11 缓存攻坚的测量工具）。

## 为什么需要它

缓存命中率由「相邻请求的最长公共前缀」决定。命中率掉点时，
usage 只告诉你 miss 了多少 token，不告诉你**哪个字节**打断了前缀。
本工具读 ENVKIT_AI_RECORD_REQ 录下的请求体（ai_record_req.go），
逐对比较相邻请求：

  · 消息级：前 N 条消息逐字节相同 → 前缀至少到这里；
  · 字符级：第一条不同的消息内部，公共字符前缀有多长；
  · 断点定位：打出断点两侧各 60 字符，人眼直接看出是谁变了
    （时间戳？记忆召回？快照？问句本身？）；
  · tools 数组单独比：它若变了，前缀在渲染层可能更早断。

## 用法

    # 录一次探针（test_cache 自起实例，子进程继承 shell 环境变量）
    $env:ENVKIT_AI_RECORD_REQ = 'D:\\BCGD\\FarmTrace\\envkit\\.gotmp\\ai-req-probe.jsonl'
    python tools/test_cache.py 2

    # 对比
    python tools/cache_prefix_diff.py .gotmp/ai-req-probe.jsonl
    python tools/cache_prefix_diff.py ... --pairs 3,4      # 只看指定相邻对
    python tools/cache_prefix_diff.py ... --verbose        # 打全部消息摘要

字符数 ≠ token 数（中文约 1.5 字符/token，英文约 4），本工具只报字符；
token 口径以 usage 事件为准，两者对照着看。
"""
import argparse
import json
import sys
from pathlib import Path

try:
    sys.stdout.reconfigure(encoding='utf-8')
except Exception:
    pass

INJECT_PREFIXES = ('（系统注入', '（系统提示')
TOOL_PREFIX = '[工具 '


def load(path):
    reqs = []
    for ln in Path(path).read_text(encoding='utf-8', errors='replace').splitlines():
        ln = ln.strip()
        if not ln:
            continue
        try:
            e = json.loads(ln)
        except Exception:
            continue
        body = e.get('body') or ''
        try:
            p = json.loads(body)
        except Exception:
            p = {}
        # messages 保留原始 JSON 文本（逐字节比，不做语义归一——
        # 上游看到的就是这些字节，归一化会把真实断点抹掉）
        msgs_raw = []
        for m in (p.get('messages') or []):
            msgs_raw.append(json.dumps(m, ensure_ascii=False, separators=(',', ':')))
        reqs.append({
            'seq': e.get('seq'), 'at': e.get('at'), 'model': e.get('model'),
            'n_msgs': len(msgs_raw), 'msgs': msgs_raw,
            'tools': json.dumps(p.get('tools') or [], ensure_ascii=False,
                                separators=(',', ':')),
            'chars': len(body), 'trunc': e.get('trunc'),
            'parsed': p,
        })
    return reqs


def msg_role(raw):
    try:
        return json.loads(raw).get('role', '?')
    except Exception:
        return '?'


def msg_content(raw):
    try:
        c = json.loads(raw).get('content')
        return c if isinstance(c, str) else json.dumps(c, ensure_ascii=False)
    except Exception:
        return ''


def last_real_question(req):
    """最后一条真实用户提问（跳过系统注入与工具结果）。"""
    for raw in reversed(req['msgs']):
        if msg_role(raw) != 'user':
            continue
        c = msg_content(raw)
        if c.startswith(INJECT_PREFIXES) or c.startswith(TOOL_PREFIX):
            continue
        return c
    return ''


def common_prefix_len(a, b):
    n = min(len(a), len(b))
    i = 0
    while i < n and a[i] == b[i]:
        i += 1
    return i


def diff_pair(prev, cur, verbose=False):
    pm, cm = prev['msgs'], cur['msgs']
    n = min(len(pm), len(cm))
    i = 0
    while i < n and pm[i] == cm[i]:
        i += 1
    common_chars = sum(len(m) for m in pm[:i])
    detail = ''
    if i < n:
        # 第一条不同的消息内部再比字符前缀
        k = common_prefix_len(pm[i], cm[i])
        common_chars += k
        a, b = pm[i], cm[i]
        lo = max(0, k - 60)
        detail = (f'  断点：msg[{i}] role={msg_role(a)} 消息内第 {k} 字符\n'
                  f'    前: …{a[lo:k]}⟦断⟧{a[k:k+60]}…\n'
                  f'    后: …{b[lo:k]}⟦断⟧{b[k:k+60]}…')
    elif len(pm) != len(cm):
        if len(cm) > len(pm):
            extra = cm[len(pm)]
            detail = (f'  前请求完整命中（{len(pm)} 条），新请求追加 {len(cm)-len(pm)} 条；'
                      f'首条追加 msg[{len(pm)}] role={msg_role(extra)}：'
                      f'{msg_content(extra)[:80]}…')
        else:
            detail = f'  ⚠ 新请求比前请求短（{len(pm)}→{len(cm)}）：历史被改写/摘要重写'
    tools_same = prev['tools'] == cur['tools']
    pct = 100.0 * common_chars / prev['chars'] if prev['chars'] else 0
    print(f"#{prev['seq']} → #{cur['seq']}  msgs {len(pm)}→{len(cm)}  "
          f"tools={'同' if tools_same else '⚠变了'}")
    print(f'  公共前缀：{i} 条整消息 + 断点消息内字符 ≈ {common_chars} 字符'
          f'（前请求共 {prev["chars"]} 字符，{pct:.1f}%）')
    if detail:
        print(detail)
    if not tools_same:
        pt, ct = prev['tools'], cur['tools']
        k = common_prefix_len(pt, ct)
        print(f'  tools 断点：第 {k} 字符  前: …{pt[max(0,k-40):k+40]}…')
    if verbose:
        for j, raw in enumerate(cm):
            mark = '=' if j < i else ('~' if j == i else '+')
            print(f'    {mark} msg[{j}] {msg_role(raw)}: {msg_content(raw)[:70]}')
    print()


def main():
    ap = argparse.ArgumentParser(description='上游请求前缀对比')
    ap.add_argument('recording', help='ENVKIT_AI_RECORD_REQ 落盘的 JSONL')
    ap.add_argument('--pairs', help='只看指定相邻对（前请求 seq，逗号分隔）')
    ap.add_argument('--verbose', action='store_true')
    a = ap.parse_args()
    reqs = load(a.recording)
    if len(reqs) < 2:
        raise SystemExit('录像里不足两条请求，无法对比')
    want = None
    if a.pairs:
        want = {int(x) for x in a.pairs.split(',')}

    # 轮次概览：按「最后一条真实提问」分组
    print('=== 请求概览（按真实提问分组）===')
    groups = []
    for r in reqs:
        q = last_real_question(r)
        if groups and groups[-1][0] == q:
            groups[-1][1].append(r)
        else:
            groups.append((q, [r]))
    for gi, (q, rs) in enumerate(groups, 1):
        seqs = [r['seq'] for r in rs]
        print(f'  轮{gi}：{q[:50]}  → 请求 {seqs}')
    print()

    print('=== 相邻请求前缀对比 ===')
    for prev, cur in zip(reqs, reqs[1:]):
        if want is not None and prev['seq'] not in want:
            continue
        diff_pair(prev, cur, a.verbose)
    return 0


if __name__ == '__main__':
    sys.exit(main())