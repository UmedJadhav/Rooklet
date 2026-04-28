#!/usr/bin/env python3
"""Summarize actual shadow observations; never infer unchosen outcomes."""
import argparse
import collections
import hashlib
import json
import statistics
from pathlib import Path
p=argparse.ArgumentParser();p.add_argument('log',type=Path);p.add_argument('--out',type=Path,required=True);args=p.parse_args()
lines=args.log.read_text().splitlines()
rows=[json.loads(s.removeprefix('PHASE10_SHADOW ')) for s in lines if s.startswith('PHASE10_SHADOW ')]
assert rows and any('PASS Phase 10 actual service shadow' in s for s in lines)
assert any('PASS cleanup verified:' in s for s in lines)
assert all(not r['decision']['applied'] and not r['decision']['allowed'] for r in rows)
ns=sorted(r['decision']['prediction_ns'] for r in rows)
result=dict(kind='actual controlplane shadow only; no policy-selected execution',records=len(rows),
            log_sha256=hashlib.sha256(args.log.read_bytes()).hexdigest(),
            reasons=dict(collections.Counter(r['decision']['reason'] for r in rows)),
            model_digests=sorted(set(r['model_digest'] for r in rows)),
            proposals=sum(r['decision']['proposed'] for r in rows),applied=0,
            prediction_ns_mean=statistics.mean(ns),prediction_ns_max=max(ns),
            prediction_ns_p99=ns[min(len(ns)-1,int(len(ns)*.99))],
            successful_executor_returns=sum(r['success'] for r in rows),
            actual_cache_hits=sum(r['cache_hit'] for r in rows),
            actual_compile_observations=sum(r['observed_compile_ns']>0 for r in rows),
            limitations='Finite control-path observations after durable insertion. Not all gateway admissions; no causal prewarm benefit or reliability claim.')
args.out.write_text(json.dumps(result,indent=2)+'\n');print(json.dumps(result,indent=2))
