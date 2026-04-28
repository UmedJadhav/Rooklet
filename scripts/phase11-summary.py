"""Parse the actual demo transcript into an explicitly simulated evidence report."""
import argparse,json,pathlib,statistics,html
p=argparse.ArgumentParser();p.add_argument('log',type=pathlib.Path);p.add_argument('output',type=pathlib.Path);a=p.parse_args()
text=a.log.read_text();rows=[];health={};control={};status=[]
for line in text.splitlines():
    for prefix,target in [('PHASE11_MEASUREMENT ',rows),('PHASE11_DEPLOYMENT_STATUS ',status)]:
        if line.startswith(prefix):
            value=json.loads(line[len(prefix):]);target.extend(value if isinstance(value,list) else [value])
    if line.startswith('PHASE11_EXECUTION_HEALTH '):health=json.loads(line.split(' ',1)[1])
    if line.startswith('PHASE11_CONTROL_HEALTH '):control=json.loads(line.split(' ',1)[1])
assert len(rows)==15 and all(row['Simulation'] for row in rows)
assert 'PASS cleanup verified:' in text
assert control.get('available') and len(health.get('Workers',[]))==2
summary={'simulation':True,'source_log':str(a.log),'control_plane':control,'execution_plane':health,'deployment':status,'cases':{}}
for name in sorted({r['Scenario'] for r in rows}):
    group=[r for r in rows if r['Scenario']==name]
    summary['cases'][name]={'samples':len(group),**{k:{'mean_ms':statistics.mean(r[k]/1e6 for r in group),'min_ms':min(r[k]/1e6 for r in group),'max_ms':max(r[k]/1e6 for r in group)} for k in ['NetworkNS','ExecutionAndLoopbackNS','DependencyNS','TotalNS']}}
a.output.mkdir(parents=True,exist_ok=True)
(a.output/'summary.json').write_text(json.dumps(summary,indent=2)+'\n')
body='<!doctype html><meta charset="utf-8"><title>Rooklet regional evidence</title><style>body{font:17px system-ui;max-width:1000px;margin:3rem auto;background:#f6f8fc;color:#192c43}article{background:white;padding:1.5rem;border:1px solid #ccd6e0;margin:1rem 0}table{width:100%;border-collapse:collapse}td,th{padding:.7rem;border-bottom:1px solid #ddd;text-align:left}small{color:#526070}</style><h1>Regional delivery evidence</h1><p>Same-VM simulation · recorded snapshot · not live health or geographic latency</p>'
body+='<article><h2>Control plane</h2><p>Authoritative control API available during the recorded status observation.</p><small>Single control database. No claim of control HA.</small></article>'
body+='<article><h2>Execution plane</h2><p>Route generation '+str(health['RouteGeneration'])+'</p><table><tr><th>Worker</th><th>Epoch</th><th>Healthy</th><th>Draining</th></tr>'
for w in health['Workers']:body+='<tr>'+''.join('<td>'+html.escape(str(w[k]))+'</td>' for k in ['Worker','Epoch','Healthy','Draining'])+'</tr>'
body+='</table></article><article><h2>Network + execution + dependency</h2><p>Five repetitions per scenario. Network/dependency delays are injected; execution includes actual RPC and isolated Wasm work.</p><table><tr><th>Scenario</th><th>Network ms</th><th>Execution ms</th><th>Dependency ms</th><th>Total ms</th></tr>'
for name,s in summary['cases'].items():body+='<tr><td>'+html.escape(name)+'</td>'+''.join('<td>%.2f</td>'%s[k]['mean_ms'] for k in ['NetworkNS','ExecutionAndLoopbackNS','DependencyNS','TotalNS'])+'</tr>'
body+='</table></article><p>Geographical regions/probes, provider apply and production readiness remain unmet. Historical cold HTTP 503 remains unexplained.</p>'
(a.output/'dashboard.html').write_text(body)
print(json.dumps(summary['cases'],indent=2))
