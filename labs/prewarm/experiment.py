#!/usr/bin/env python3
"""Original CC0 scheduling fixtures. Standard-library-only frozen experiment."""
import argparse
import hashlib
import json
import math
import platform
import random
import statistics
import subprocess
import time
from pathlib import Path

NAMES = ['interarrival_s', 'rate_10s', 'artifact_bytes', 'compile_ms', 'memory_pressure', 'cold_ms']
HORIZON = 10

def write(path, value):
    path.write_text(json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False) + '\n')

def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def trace(seed, scenario):
    rng = random.Random(seed)
    events = []
    for tenant in range(4):
        # Independent exogenous arrivals: policy does not change demand.
        workload = f'{scenario}-{tenant}'
        size = (tenant + 1) * 500000
        if scenario == 'unseen-size':
            size = 12000000
        cost = 120 + size / 2000
        for second in range(1200):
            rate = [0.05, 0.15, 0.4, 0.8][tenant]
            if scenario == 'burst':
                rate = 0.95 if second % 60 < 10 else 0.01
            if scenario == 'new-tenant':
                rate = 0.3 if second > 850 else 0
            if rng.random() < rate:
                events.append(dict(t=second + rng.random(), tenant=workload,
                                   artifact=workload, size=size, oracle_compile_ms=cost))
    events.sort(key=lambda r: r['t'])
    history = {}
    for r in events:
        t = r['t']
        hist = history.setdefault(r['artifact'], [])
        previous = hist[-1] if hist else None
        known = previous is not None and previous['t'] + r['oracle_compile_ms']/1000 < t
        r['available_at'] = t
        r['profile_observed_at'] = previous['t'] + r['oracle_compile_ms']/1000 if known else None
        r['features'] = [t-previous['t'] if previous else 0,
                         sum(t-x['t'] <= 10 for x in hist)/10, r['size'],
                         r['oracle_compile_ms'] if known else 0,
                         0.2 + 0.6 * rng.random(),
                         r['oracle_compile_ms']+20 if known else 0]
        r['missing'] = not known
        if scenario == 'degraded' and int(t) % 3 == 0:
            r['missing'] = True
        r['label'] = 0
        hist.append(r)
        if previous:
            previous['label'] = int(t - previous['t'] <= HORIZON)
    # No right-censored labels within ten seconds of each partition boundary.
    for r in events:
        t = r['t']
        r['split'] = 'train' if t < 590 else 'validation' if 600 <= t < 790 else 'test' if 800 <= t < 1190 else 'gap'
    return events

def sigmoid(x):
    return 1/(1+math.exp(-max(-40, min(40, x))))

def train(rows, ablate=False):
    rows = [r for r in rows if not r['missing']]
    means = [statistics.mean(r['features'][i] for r in rows) for i in range(6)]
    scales = [max(1e-9, statistics.pstdev(r['features'][i] for r in rows)) for i in range(6)]
    xs = [[(v-means[i])/scales[i] if not(ablate and i < 2) else 0 for i, v in enumerate(r['features'])] for r in rows]
    w = [0.]*6
    bias = 0.
    for _ in range(400):
        grad = [0.]*6
        gb = 0.
        for r, x in zip(rows, xs):
            d = sigmoid(bias + sum(a*b for a,b in zip(w,x))) - r['label']
            gb += d
            for i in range(6):
                grad[i] += d*x[i]
        bias -= .05*gb/len(rows)
        w = [v - .05*(grad[i]/len(rows)+.001*v) for i,v in enumerate(w)]
    return dict(version='prewarm-v1' + ('-ablation' if ablate else ''), names=NAMES,
                mean=means, scale=scales, weights=w, bias=bias, threshold=.5)

def probability(model, features):
    return sigmoid(model['bias'] + sum(w*(x-m)/s for w,x,m,s in zip(model['weights'],features,model['mean'],model['scale'])))

def propose(policy, row, model):
    if policy == 'none':
        return False
    if policy == 'ttl':
        return True
    if policy == 'moving-average':
        return not row['missing'] and row['features'][1] >= .2
    # Mirror the serving guard; fixture profiles above supported artifact range
    # and feature shifts outside 8 training standard deviations are rejected.
    if row['missing'] or row['size'] > 10*1024*1024:
        return False
    if any(abs((x-m)/s) > 8 for x,m,s in zip(row['features'],model['mean'],model['scale'])):
        return False
    return probability(model, row['features']) >= .5

def replay(rows, policy, model, multiplier):
    # Empty cache at each held-out partition, even though feature histories are
    # observational fixture profiles. No future demand is used to choose leases.
    slots = []
    out = dict(offered=0, completed=0, rejected=0, sla_misses=0, unused_warms=0,
               idle_mib_seconds=0., extra_latency_ms=0., compile_ms=0., predictions_ms=0.,
               warm_hits=0, proposals=0, hard_rejections=0)
    timings = []
    def charge(slot, until):
        idle = max(0, min(until, slot['expiry']) - slot['last_finish'])
        out['idle_mib_seconds'] += idle*128
        if slot['retain'] and not slot['used']:
            out['unused_warms'] += 1
    for row in rows:
        t = row['t']
        out['offered'] += 1
        keep = []
        for slot in slots:
            if slot['expiry'] <= t:
                charge(slot, slot['expiry'])
            else:
                keep.append(slot)
        slots = keep
        hit = next((s for s in slots if s['tenant'] == row['tenant'] and s['artifact'] == row['artifact'] and s['last_finish'] <= t), None)
        # Idle retained slots still own their tenant reservation until expiry.
        # Only a same-tenant, same-artifact hit reuses that reservation.
        same_reserved = any(s['tenant'] == row['tenant'] for s in slots)
        if row['size'] > 10*1024*1024 or (not hit and (len(slots) >= 2 or same_reserved)):
            out['rejected'] += 1
            out['sla_misses'] += 1
            out['hard_rejections'] += 1
            continue
        if hit:
            hit['used'] = True
            charge(hit, t)
            slots.remove(hit)
            out['warm_hits'] += 1
        compile_ms = 0 if hit else row['oracle_compile_ms']*multiplier
        latency = compile_ms + 20
        out['compile_ms'] += compile_ms
        out['extra_latency_ms'] += compile_ms
        out['sla_misses'] += int(latency > 500)
        out['completed'] += 1
        start = time.perf_counter_ns()
        retain = propose(policy, row, model)
        elapsed = (time.perf_counter_ns()-start)/1e6
        timings.append(elapsed)
        out['predictions_ms'] += elapsed
        out['proposals'] += int(retain)
        finish = t + latency/1000
        slots.append(dict(tenant=row['tenant'], artifact=row['artifact'], last_finish=finish,
                          expiry=finish+(10 if retain else 0), retain=retain, used=False))
    for slot in slots:
        charge(slot, slot['expiry'])
    out['total_cost'] = (out['extra_latency_ms'] + .1*out['idle_mib_seconds'] +
                         .1*out['compile_ms'] + 5000*out['rejected'] + out['predictions_ms'])
    out['prediction_p99_ms'] = sorted(timings)[min(len(timings)-1, int(len(timings)*.99))] if timings else 0
    return out

def quality(rows, model):
    rows = [r for r in rows if not r['missing']]
    bins = [[] for _ in range(5)]
    for r in rows:
        p = probability(model, r['features'])
        bins[min(4, int(p*5))].append((p,r['label']))
    return dict(n=len(rows), brier=statistics.mean((probability(model,r['features'])-r['label'])**2 for r in rows) if rows else None,
                calibration=[dict(n=len(b), probability=statistics.mean(x[0] for x in b), observed=statistics.mean(x[1] for x in b)) for b in bins if b])

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('output', type=Path)
    args = parser.parse_args()
    root = args.output
    root.mkdir(parents=True, exist_ok=False) # Do not silently replace held-out run.
    scenarios = ['regular','burst','new-tenant','unseen-size','degraded']
    models = {}
    # Write training and validation partitions, fit and freeze all models before
    # loading test partitions in the evaluation pass below.
    for seed in range(100,105):
        for scenario in scenarios:
            rows = trace(seed,scenario)
            for split in ['train','validation','test']:
                write(root/f'{seed}-{scenario}-{split}.json', [r for r in rows if r['split']==split])
        rows = json.loads((root/f'{seed}-regular-train.json').read_text())
        models[seed] = train(rows)
        write(root/f'{seed}-model.json', models[seed])
        write(root/f'{seed}-ablation.json', train(rows, True))
    frozen = {p.name:digest(p) for p in root.glob('*model.json')}
    write(root/'frozen.json', frozen)
    results = []
    for seed in range(100,105):
        for scenario in scenarios:
            for split in (['validation','test'] if scenario=='regular' else ['test']):
                rows = json.loads((root/f'{seed}-{scenario}-{split}.json').read_text())
                for mult in [.5,1,2]:
                    for policy in ['none','ttl','moving-average','learned','ablation']:
                        model = json.loads((root/f'{seed}-ablation.json').read_text()) if policy=='ablation' else models[seed]
                        result = replay(rows,policy,model,mult)
                        results.append(dict(seed=seed, scenario=scenario, split=split, cold_multiplier=mult, policy=policy, **result))
    write(root/'results.json',results)
    qualities = {str(seed):quality(json.loads((root/f'{seed}-regular-test.json').read_text()),models[seed]) for seed in models}
    write(root/'quality.json',qualities)
    comparisons = []
    for scenario in scenarios:
        for baseline in ['none','ttl','moving-average']:
            paired = []
            passing = True
            for seed in range(100,105):
                select = lambda pol: next(r for r in results if r['scenario']==scenario and r['split']=='test' and r['seed']==seed and r['cold_multiplier']==1 and r['policy']==pol)
                a,b = select('learned'),select(baseline)
                paired.append((b['total_cost']-a['total_cost'])/b['total_cost'])
                passing &= a['total_cost'] <= .9*b['total_cost'] and a['sla_misses']<=b['sla_misses'] and a['rejected']<=b['rejected'] and a['prediction_p99_ms']<=1
            rng = random.Random(991)
            boot = sorted(statistics.mean(rng.choices(paired,k=5)) for _ in range(2000))
            comparisons.append(dict(scenario=scenario, baseline=baseline, reductions=paired, mean=statistics.mean(paired), bootstrap95=[boot[49],boot[1949]], numerical_gate=passing))
    write(root/'summary.json',dict(comparisons=comparisons, serving='no-prewarm', canary=False,
         reason='Synthetic fixture evidence cannot satisfy independent real-workload/reliability gate. No automatic activation.'))
    golden = []
    for row in json.loads((root/'100-regular-validation.json').read_text())[:20]:
        golden.append(dict(features=row['features'], probability=probability(models[100],row['features'])))
    write(root/'golden.json',golden)
    manifest = dict(schema='prewarm-trace-v1', license='CC0-1.0', seeds=list(range(100,105)),
                    source=subprocess.check_output(['git','rev-parse','HEAD'],text=True).strip(),
                    generator_sha256=digest(Path(__file__)), protocol_sha256=digest(Path('docs/experiments/phase10-protocol.md')),
                    host=platform.platform(), python=platform.python_version(),
                    provenance='Original generated arrivals and isolated profile oracle. Not measured customer data.',
                    files={p.name:digest(p) for p in sorted(root.iterdir()) if p.is_file()})
    write(root/'manifest.json',manifest)
    print(json.dumps(json.loads((root/'summary.json').read_text()),indent=2))

if __name__=='__main__':
    main()
