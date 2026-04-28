#!/usr/bin/env python3
import collections,hashlib,json,pathlib,statistics,sys
root=pathlib.Path(sys.argv[1])
def quant(xs):
 xs=sorted(xs);return {str(p):xs[int((len(xs)-1)*p)] for p in [.5,.95,.99]}
trials=json.loads((root/'scheduler.json').read_text());out={}
for policy in sorted(set(t['Policy'] for t in trials)):
 runs=[t for t in trials if t['Policy']==policy];rows=[s for t in runs for s in t['Samples']];success=[s for s in rows if s['outcome']=='success']
 out[policy]={'outcomes':dict(collections.Counter(s['outcome'] for s in rows)),'success_per_trial':[sum(s['outcome']=='success' for s in t['Samples']) for t in runs],'worker_completions':dict(collections.Counter(s['detail']['worker'] for s in success)),'latency_ns':quant([s['latency_ns'] for s in success]),'placement_ns':quant([s['detail']['placement_ns'] for s in success])}
(root/'scheduler-summary.json').write_text(json.dumps(out,indent=2)+'\n')
cache=root/(sys.argv[2] if len(sys.argv)>2 else 'review-vm')/'cache.json'
if cache.exists():
 rows=json.loads(cache.read_text());result={}
 for budget in sorted(set(r['Budget'] for r in rows)):
  for policy in ['global-lru','tenant-budget']:
   selected=[r for r in rows if r['Budget']==budget and r['Policy']==policy];hot=[r for r in selected if r['Tenant']=='hot']
   result[f'{budget}/{policy}']={'requests':len(selected),'errors':sum(bool(r['Error']) for r in selected),'hot_hit_rate':sum(r['Hit'] for r in hot)/len(hot),'hot_latency_ns':quant([r['Nanos'] for r in hot]),'hot_mean_ns_by_trial':[statistics.mean(r['Nanos'] for r in hot if r['Trial']==t) for t in range(5)],'max_retained_artifact_bytes':max(r['Stats']['artifact_cache_bytes'] for r in selected),'max_entries':max(r['Stats']['compiled_entries'] for r in selected)}
 (root/'cache-summary.json').write_text(json.dumps(result,indent=2)+'\n')
 # Reconstruct every generated immutable module identity from the versioned
 # cachebench fixture builder. Each guest exports add(i32,i32)->i32.
 prefix=bytes([0,97,115,109,1,0,0,0,1,7,1,96,2,127,127,1,127,3,2,1,0,7,7,1,3,97,100,100,0,0,10,9,1,7,0,32,0,32,1,106,11,0]);digests={}
 for size in [4096,65536]:
  n=size;leb=[]
  while True:
   byte=n&127;n>>=7;leb.append(byte|(128 if n else 0))
   if not n:break
  for index in [0]+[i+1 for i in range(250) if i%5]:
   payload=bytearray(size);s=str(index).encode();payload[1:1+len(s)]=s
   digests[f'{size}/{index}']=hashlib.sha256(prefix+bytes(leb)+payload).hexdigest()
 (root/'cache-artifact-digests.json').write_text(json.dumps(digests,indent=2)+'\n')
