#!/usr/bin/env python3
"""Summarize retained actual-command samples, preserving every outcome."""
import argparse
import hashlib
import json
import math
import pathlib
import random
import statistics

p = argparse.ArgumentParser()
p.add_argument('log', type=pathlib.Path)
p.add_argument('--out', type=pathlib.Path, required=True)
args = p.parse_args()
raw = args.log.read_bytes()
records = []
for line in raw.decode().splitlines():
    if line.startswith('{'):
        item = json.loads(line)
        if item.get('kind') == 'phase09_sample':
            records.append(item)
assert 'PASS Phase 9 real trained Wasm' in raw.decode(), 'incomplete demo'
assert 'PASS cleanup verified' in raw.decode(), 'cleanup not verified'
expected = {'empty-control-baseline': 5, 'cold-code-and-model': 5,
            'warm-code-fresh-model': 40, 'distribution-shift': 5,
            'unit-change-rejected': 5, 'reorder-rejected': 5,
            'bad-model': 1, 'rollback': 1}
assert len(records) == sum(expected.values())

def percentile(values, q):
    return sorted(values)[max(0, math.ceil(q * len(values)) - 1)]

summary = {}
for work, count in expected.items():
    rows = [r for r in records if r['workload'] == work]
    assert len(rows) == count
    times = [r['client_ns'] / 1e6 for r in rows]
    # Resample trial means rather than pretending all warm calls independent.
    trial_means = [statistics.mean(r['client_ns'] / 1e6 for r in rows if r['trial'] == t)
                   for t in sorted({r['trial'] for r in rows})]
    rng = random.Random(9)
    boot = [statistics.mean(rng.choices(trial_means, k=len(trial_means))) for _ in range(2000)]
    loads = [int(r['model_load_ns']) / 1e6 for r in rows if r.get('model_load_ns')]
    summary[work] = {'n': count, 'outcomes': {str(s): sum(r['status'] == s for r in rows) for s in sorted({r['status'] for r in rows})},
                     'client_ms_mean': statistics.mean(times), 'client_ms_p50': percentile(times, .5),
                     'client_ms_p95': percentile(times, .95), 'client_ms_p99': percentile(times, .99),
                     'client_ms_min': min(times), 'client_ms_max': max(times),
                     'trial_mean_bootstrap_95': [percentile(boot, .025), percentile(boot, .975)] if len(trial_means) > 1 else None,
                     'fresh_guest_model_load_ms_mean': statistics.mean(loads) if loads else None,
                     'fresh_guest_model_load_ms_max': max(loads) if loads else None}
args.out.write_text(json.dumps({'raw_sha256': hashlib.sha256(raw).hexdigest(), 'samples': len(records),
    'method': 'sequential local HTTPS; nearest-rank tails; seeded 2000-resample trial-mean bootstrap; five trials have low statistical power; singleton scenarios have no uncertainty estimate',
    'groups': summary}, indent=2) + '\n')
print(json.dumps(summary, indent=2))
