#!/usr/bin/env python3
"""Verify frozen evidence bytes and deterministic fixture/model reproduction."""
import json
import sys
from pathlib import Path
from experiment import digest, trace, train
root=Path(sys.argv[1])
manifest=json.loads((root/'manifest.json').read_text())
for name,expected in manifest['files'].items():
    assert digest(root/name)==expected,name
for seed in range(100,105):
    for scenario in ['regular','burst','new-tenant','unseen-size','degraded']:
        generated=trace(seed,scenario)
        for split in ['train','validation','test']:
            stored=json.loads((root/f'{seed}-{scenario}-{split}.json').read_text())
            assert stored==[r for r in generated if r['split']==split]
    training=json.loads((root/f'{seed}-regular-train.json').read_text())
    assert train(training)==json.loads((root/f'{seed}-model.json').read_text())
    assert train(training,True)==json.loads((root/f'{seed}-ablation.json').read_text())
print('PASS all manifest digests, every trace, five frozen models and ablations; reproduction only, no new holdout evaluation')
