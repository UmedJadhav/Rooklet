#!/usr/bin/env python3
"""Summarize measured JSONL; preserve range rather than inventing p99 from n=5."""
import collections
import json
import statistics
import sys

rows = [json.loads(line) for line in open(sys.argv[1]) if line.strip().startswith('{')]
groups = collections.defaultdict(list)
for row in rows:
    if row.get('kind') == 'timing':
        groups[row['mode'], row['guest'], row['cache_state']].append(row)
print('# Phase 2 observed stage timings')
print('\nMicroseconds: median [minimum, maximum]; raw samples are retained in JSONL. '
      'Range is descriptive variability, not a confidence interval. No p99 estimate from five samples.\n')
print('| Mode / guest / cache | n | Read+hash | Validate/compile | Instantiate | Execute | Decode | Total |')
print('|---|---:|---:|---:|---:|---:|---:|---:|')
for key, values in sorted(groups.items()):
    cells = []
    for field in ('read_ns', 'compile_ns', 'instantiate_ns', 'execute_ns', 'decode_ns', 'total_ns'):
        samples = [(r['engine_timing'][field] if field == 'compile_ns' else r[field])/1000 for r in values]
        cells.append(f'{statistics.median(samples):.2f} [{min(samples):.2f}, {max(samples):.2f}]')
    print('| ' + ' / '.join(key) + f' | {len(values)} | ' + ' | '.join(cells) + ' |')
manifest = next(r for r in rows if r.get('Kind') == 'manifest')
baseline = manifest['TimerBaselineNS']
print(f'\nEmpty timer baseline (n={len(baseline)}): median {statistics.median(baseline):.0f} ns '
      f'[{min(baseline)}, {max(baseline)}]. No subtraction applied.')
print('\n## Resource observations\n')
print('| Mode / phase | calls | RSS KiB | FDs | Go heap bytes | active programs / instances | cache bytes / entries |')
print('|---|---:|---:|---:|---:|---:|---:|')
for r in rows:
    if 'RSSKiB' not in r:
        continue
    s = r['Stats']
    print(f"| {r['Mode']} / {r['Kind']} | {r['Calls']} | {r['RSSKiB']} | {r['FDs']} | {r['HeapAlloc']} | "
          f"{s['active_programs']} / {s['active_instances']} | {s['artifact_cache_bytes']} / {s['compiled_entries']} |")
print('\nRSS/FD -1 means unavailable. RSS includes the entire sequential experiment process, '
      'including earlier trials/modes and allocator retention. These are finite observations after GC, '
      'not precise per-invocation accounting or a hard compiled-memory bound.')
