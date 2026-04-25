#!/usr/bin/env python3
"""Post-holdout replay correction audit. Never retrains or replaces old evidence."""
import argparse
import hashlib
import json
import math
import subprocess
from pathlib import Path
from unittest.mock import patch
from experiment import replay, write


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('evidence', type=Path)
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    base, out = args.evidence, args.output
    out.mkdir(parents=True, exist_ok=False)
    # Verify the historical manifest and all files before reading results.
    manifest = json.loads((base/'manifest.json').read_text())
    for name, expected in manifest['files'].items():
        assert sha(base/name) == expected, name
    comparisons = []
    for partition in ['offline', 'valid-size']:
        root = base/partition
        for old in json.loads((root/'results.json').read_text()):
            seed, policy = old['seed'], old['policy']
            if partition == 'offline':
                rows = json.loads((root/f"{seed}-{old['scenario']}-{old['split']}.json").read_text())
                multiplier = old['cold_multiplier']
            else:
                rows = json.loads((root/f'{seed}-trace.json').read_text())
                multiplier = 1
            model_name = 'ablation' if policy == 'ablation' else 'model'
            model = json.loads((base/'offline'/f'{seed}-{model_name}.json').read_text())
            # Deterministic clock excludes measured timing, never outcome costs.
            with patch('experiment.time.perf_counter_ns', return_value=0):
                current = replay(rows, policy, model, multiplier)
            for key, value in current.items():
                if key in ['predictions_ms', 'prediction_p99_ms']:
                    continue
                expected = old[key] - old['predictions_ms'] if key == 'total_cost' else old[key]
                assert math.isclose(value, expected, rel_tol=0, abs_tol=1e-8), (old, key, value, expected)
            comparisons.append(dict(partition=partition, seed=seed, policy=policy,
                                    scenario=old.get('scenario', 'valid-size'), split=old.get('split', 'test'),
                                    cold_multiplier=multiplier, corrected_without_timing=current))
    # New diagnostics use hand-specified rows, not fresh statistical holdouts.
    def row(t, tenant, artifact):
        return dict(t=t, tenant=tenant, artifact=artifact, size=100,
                    oracle_compile_ms=100, missing=False, features=[1, 1, 100, 100, .5, 120])
    cases = {
        'idle-same-tenant-different-artifact': [row(0, 'same', 'a'), row(1, 'same', 'b')],
        'same-artifact-different-tenant': [row(0, 'a', 'same'), row(1, 'b', 'same')],
        'expiry-releases-tenant': [row(0, 'same', 'a'), row(10.12, 'same', 'b')],
        'same-tenant-warm-hit': [row(0, 'same', 'a'), row(1, 'same', 'a')],
    }
    diagnostics = {}
    for name, rows in cases.items():
        with patch('experiment.time.perf_counter_ns', return_value=0):
            diagnostics[name] = dict(rows=rows, result=replay(rows, 'ttl', {}, 1))
    write(out/'comparisons.json', comparisons)
    write(out/'diagnostics.json', diagnostics)
    write(out/'manifest.json', dict(source=subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(),
          kind='post-holdout correction audit; no tuning or fresh test claim',
          historical_manifest_sha256=sha(base/'manifest.json'),
          replay_sha256=sha(Path('labs/prewarm/experiment.py')), audit_sha256=sha(Path(__file__)),
          comparisons=len(comparisons), numerical_tolerance=1e-8,
          files={p.name:sha(p) for p in out.iterdir()}))
    print(f'PASS {len(comparisons)} historical replay rows: every timing-independent outcome and cost identical (absolute cost tolerance 1e-8).')
    print('PASS historical manifest and every listed file unchanged; no model training or parameter change.')
    print('Post-holdout multi-artifact/tenant diagnostics retained separately; no canary.')


if __name__ == '__main__':
    main()
