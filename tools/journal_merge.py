#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""journal_merge.py —— 把多份断点日志合并成一份（3.11 扩样本批的配套工具）。

## 为什么需要它

扩样本批不是一次跑完的：日常批 17×3 先跑，关键类再用
`--only kill_service,hang_service,... --repeat 8 --journal tail.jsonl`
补采，最后合并成里程碑批。此前这一步是 PowerShell 手工做的
（读旧 journal → 替换指定类的行 → 写回），没有校验、没有留痕，
替换错了没人知道。本工具把合并规则写死并打印每一次覆盖：

  · 同一 (injection, run)：**结论行优先于装置错误行**（ERROR = 没结论，
    与 --resume 的重测语义一致——装置故障不该抹掉已测出的结论）；
  · 两条都是结论（或都是 ERROR）：**后出现的赢**（重跑覆盖旧结论）；
  · 每一次覆盖都打印出来，静默覆盖等于没有合并规则。

## 用法

    # 合并并写出（随后用 --report-only 重生成报告）
    python tools/journal_merge.py base.jsonl tail.jsonl -o merged.jsonl
    python tools/recovery_sandbox.py --journal merged.jsonl --report-only

    # 只看统计，不写文件
    python tools/journal_merge.py base.jsonl tail.jsonl --stats

输入顺序即优先级：后面的文件覆盖前面的（同键且同为结论时）。
"""
import argparse
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / 'tools'))
import recovery_rate as rr  # noqa: E402


def _is_error_row(row):
    """与 recovery_sandbox._is_error_row 同一语义：六维全 ERROR = 没结论。"""
    vs = (row.get('verdicts') or {}).values()
    return bool(vs) and all((v or {}).get('status') == 'ERROR' for v in vs)


def load_rows(path):
    """读一份 journal，返回 [(key, row)]，保持文件内顺序。半行/坏行跳过并计数。"""
    p = Path(path)
    if not p.exists():
        raise SystemExit(f'文件不存在：{path}')
    rows, bad = [], 0
    for ln in p.read_text(encoding='utf-8', errors='replace').splitlines():
        ln = ln.strip()
        if not ln:
            continue
        try:
            row = json.loads(ln)
        except Exception:       # noqa: BLE001  半行（进程中途被杀）
            bad += 1
            continue
        if not isinstance(row, dict) or 'injection' not in row or 'run' not in row:
            bad += 1
            continue
        rows.append(((row['injection'], row['run']), row))
    if bad:
        print(f'  ⚠ {p.name}：跳过 {bad} 行坏行/半行（解析不了 = 没有结论）')
    return rows


def merge(paths):
    """按规则合并，返回 (merged_rows, overrides)。merged 按注入表顺序 + 轮次排序。"""
    known = {i['kind'] for i in rr.INJECTIONS}
    order = {i['kind']: n for n, i in enumerate(rr.INJECTIONS)}
    best, src = {}, {}
    overrides = []
    for path in paths:
        for key, row in load_rows(path):
            k = key[0]
            if k not in known:
                print(f'  ⚠ 未知注入类 {k!r}（不在 INJECTIONS 里，报告不会包含它）')
            if key not in best:
                best[key], src[key] = row, path
                continue
            old, old_src = best[key], src[key]
            old_err, new_err = _is_error_row(old), _is_error_row(row)
            if old_err and not new_err:
                # 结论覆盖 ERROR：无论顺序，装置故障不该抹掉结论。
                best[key], src[key] = row, path
                overrides.append((key, old_src, path, '结论覆盖装置错误行'))
            elif new_err and not old_err:
                overrides.append((key, path, old_src, '保留已有结论，丢弃后来的装置错误行'))
            else:
                # 同为结论或同为 ERROR：后出现的赢。
                best[key], src[key] = row, path
                overrides.append((key, old_src, path, '后跑覆盖先跑'))
    merged = [best[k] for k in sorted(
        best, key=lambda k: (order.get(k[0], 999), k[1]))]
    return merged, overrides


def print_stats(merged, min_samples):
    known = {i['kind'] for i in rr.INJECTIONS}
    by_kind = {}
    for r in merged:
        by_kind.setdefault(r['injection'], []).append(r)
    print(f'\n合并后共 {len(merged)} 行，{len(by_kind)} 类：')
    for inj in rr.INJECTIONS:
        k = inj['kind']
        rs = by_kind.get(k, [])
        if not rs:
            continue
        errs = sum(1 for r in rs if _is_error_row(r))
        runs = sorted(r['run'] for r in rs)
        flag = ''
        if len(rs) < min_samples:
            flag += f'  ⚠样本不足（<{min_samples}）'
        if errs:
            flag += f'  ⚠含 {errs} 行装置错误（--resume 会重测）'
        stage = f"  [stage={inj['stage']}]" if inj.get('stage') else ''
        print(f'  {k:<20} {len(rs)} 行  runs={runs}{stage}{flag}')
    missing = [i['kind'] for i in rr.default_injections()
               if i['kind'] not in by_kind]
    if missing:
        print(f'  ⚠ 默认评测集缺类：{missing}')


def main():
    ap = argparse.ArgumentParser(description='合并多份恢复评测断点日志')
    ap.add_argument('journals', nargs='+', help='输入 jsonl（顺序即优先级，后覆盖先）')
    ap.add_argument('-o', '--out', help='合并结果写出路径（不给则只打印统计）')
    ap.add_argument('--stats', action='store_true', help='只打印统计，不写文件')
    ap.add_argument('--min-samples', type=int, default=3)
    a = ap.parse_args()
    if a.out and a.stats:
        raise SystemExit('-o 与 --stats 互斥')

    merged, overrides = merge(a.journals)
    if overrides:
        print(f'\n覆盖记录（{len(overrides)} 次）：')
        for key, old_src, new_src, why in overrides:
            print(f'  {key[0]} run{key[1]}：{Path(old_src).name} → '
                  f'{Path(new_src).name}（{why}）')
    print_stats(merged, a.min_samples)

    if a.out and not a.stats:
        out = Path(a.out)
        with open(out, 'w', encoding='utf-8') as f:
            for r in merged:
                f.write(json.dumps(r, ensure_ascii=False) + '\n')
        print(f'\n已写出：{out}（{len(merged)} 行）')
        print('下一步：python tools/recovery_sandbox.py '
              f'--journal {out} --report-only')
    return 0


if __name__ == '__main__':
    sys.exit(main())