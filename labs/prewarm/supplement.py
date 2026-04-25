#!/usr/bin/env python3
"""Post-holdout diagnostic, never a new tuning/evaluation opportunity.
Run valid but unseen 6MB artifacts using the already frozen seed models. The
original oversize scenario tested admission rejection only. No model changes.
"""
import json
import sys
from pathlib import Path
from experiment import trace, replay, write, digest

root=Path(sys.argv[1])
out=Path(sys.argv[2]);out.mkdir(parents=True,exist_ok=False)
results=[]
for seed in range(100,105):
    # A separate trace holds timestamps/demand fixed and changes the fixture
    # profile. This is a declared simulator intervention, not a logged outcome.
    rows=trace(seed,'unseen-valid-size')
    for row in rows:
        row['size']=6000000
        row['oracle_compile_ms']=3120
        row['features'][2]=6000000
        if not row['missing']:
            # Prior oracle availability must be rechecked after increasing cost.
            prior_start=row['profile_observed_at']-(120+(int(row['tenant'][-1])+1)*250)/1000
            row['profile_observed_at']=prior_start+3.12
            row['missing']=row['profile_observed_at']>=row['t']
            row['features'][3]=3120
            row['features'][5]=3140
        if row['missing']:
            row['features'][3]=row['features'][5]=0
            row['profile_observed_at']=None
    rows=[r for r in rows if r['split']=='test']
    write(out/f'{seed}-trace.json',rows)
    model=json.loads((root/f'{seed}-model.json').read_text())
    for policy in ['none','ttl','moving-average','learned']:
        results.append(dict(seed=seed,policy=policy,**replay(rows,policy,model,1)))
write(out/'results.json',results)
write(out/'manifest.json',dict(kind='post-holdout diagnostic; no tuning',script=digest(Path(__file__)),
      original_manifest=digest(root/'manifest.json'),files={p.name:digest(p) for p in out.iterdir()}))
print(json.dumps(results,indent=2))
