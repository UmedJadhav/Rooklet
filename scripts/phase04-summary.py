#!/usr/bin/env python3
"""Summarize recorded overload trials without dropping rejected arrivals."""
import json
import pathlib
import statistics

rows = [json.loads(line) for line in pathlib.Path('docs/evidence/phase-04/overload.jsonl').read_text().splitlines()]
trials = [row for row in rows if row['kind'] == 'trial']
assert len(trials) == 5
assert all(row['offered'] == row['success'] + row['rejected'] + row['other'] + row['generator_skipped'] for row in trials)
print('trial offered success rejected errors skipped max_queue max_active success_p99_ms max_drift_ms')
for row in trials:
    print(*(row[key] for key in ['trial', 'offered', 'success', 'rejected', 'other', 'generator_skipped', 'max_queue', 'max_active']), round(row['success_p99_ns'] / 1e6, 3), round(row['max_generator_drift_ns'] / 1e6, 3))
values = [row['success_p99_ns'] / 1e6 for row in trials]
print(f'Trial success p99 range: {min(values):.3f}–{max(values):.3f} ms; mean of trial p99s: {statistics.mean(values):.3f} ms (not pooled p99).')
print('Five finite same-host trials; ranges describe observed variation, not confidence intervals or production SLOs.')
