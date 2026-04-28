#!/usr/bin/env python3
"""Empirical percentiles and bootstrap repeated-trial means; no provider prices."""
import collections,json,math,pathlib,random,statistics,sys
root=pathlib.Path(sys.argv[1]);report={}
def pct(xs,p):
    xs=sorted(xs);return xs[int((len(xs)-1)*p)] if xs else None
def bootstrap(xs):
    rng=random.Random(8)
    means=[statistics.mean(rng.choices(xs,k=len(xs))) for _ in range(2000)]
    return {'mean':statistics.mean(xs),'min':min(xs),'max':max(xs),'bootstrap_trial_mean_95_percent':[pct(means,.025),pct(means,.975)]}
# Explicit hypothetical allocation rates, NOT cloud quotes or billing tariffs.
cost_hour={'execution_host':.10,'allocated_idle':.02,'artifact_storage':.001,'metadata':.003,'telemetry':.002,'payment_cost':0.0}
for name in ['empty','noop','json','cpu','allocation','output','cold','inference','burst','idle','startup']:
    runs=[json.loads(p.read_text()) for p in sorted(root.glob(name+'-*.json'))]
    if name=='startup' and (root/'startup.json').exists():runs=[json.loads((root/'startup.json').read_text())]
    if not runs:continue
    samples=[s for r in runs for s in r['samples']];counts=collections.Counter(s['outcome'] for s in samples);sent=[s for s in samples if s['actual_unix_ns']]
    successful=[s for s in sent if s['outcome']=='success'];all_details=[s['detail'] for s in sent if isinstance(s.get('detail'),dict) and 'supervisor' in s['detail']];details=[s['detail'] for s in successful if isinstance(s.get('detail'),dict) and 'executor' in s['detail']]
    metric=lambda path:[d[path[0]][path[1]] if len(path)==2 else d[path[0]] for d in details]
    quant=lambda xs:{'p50':pct(xs,.50),'p95':pct(xs,.95),'p99':pct(xs,.99)}
    duration=sum(r['elapsed_seconds'] for r in runs)
    costs=[(sum(cost_hour.values())*r['elapsed_seconds']/3600+r['response_bytes']/(1<<30)*.01)/r['outcomes']['success'] for r in runs if r['outcomes'].get('success',0)]
    entry={'offered':len(samples),'sent':len(sent),'sent_fraction_of_offered':len(sent)/len(samples),'generator_drop_fraction':sum(v for k,v in counts.items() if k.startswith('generator_'))/len(samples),'outcomes':dict(counts),'rates_per_offered':{k:v/len(samples) for k,v in counts.items()},'latency_all_sent_ns':quant([s['latency_ns'] for s in sent]),'latency_success_ns':quant([s['latency_ns'] for s in successful]),'scheduled_latency_all_sent_ns':quant([s['scheduled_latency_ns'] for s in sent]),'generator_lag_ns':quant([s['send_lag_ns'] for s in sent]),'throughput_success_per_second':bootstrap([r['successful_throughput'] for r in runs]),'hypothetical_cost_per_success_usd':bootstrap(costs) if costs else None,'generator_max_cpu_cores':max(r['generator_cpu_core_utilization'] for r in runs),'generator_network_max_lower_bound_bytes_per_second':max(r['response_bytes_per_second'] for r in runs)}
    if details:
        entry.update({'executor_rss_bytes':quant(metric(['executor_rss_bytes'])),'guest_memory_observed_bytes':quant(metric(['executor','GuestMemoryBytes'])),'allocation_bytes_per_success':quant(metric(['executor','AllocationBytes'])),'allocation_bytes_per_second_lower_bound':sum(metric(['executor','AllocationBytes']))/duration,'executor_cpu_seconds':sum(metric(['supervisor','CPUUsageMicros']))/1e6,'cache_bytes':quant(metric(['executor','CacheBytes'])),'cache_hit_fraction':sum(metric(['executor','CacheHit']))/len(details),'artifact_misses':sum(metric(['artifact_miss'])),'compiled_misses':sum(metric(['compiled_code_miss'])),'executor_cold_starts':sum(metric(['executor_cold_start'])),'compile_ns':quant(metric(['executor','CompileNanos'])),'instantiate_ns':quant(metric(['executor','InstantiateNanos'])),'guest_execute_ns':quant(metric(['executor','GuestExecuteNanos']))})
    entry['completed_http_responses']=sum(s['status']>0 for s in sent)
    entry['executor_admitted']=sum(d['supervisor']['PID']>0 for d in all_details)
    entry['guest_execution_observed']=sum(d['executor']['GuestExecuteNanos']>0 for d in all_details)
    entry['guest_http_error_responses']=sum(d['executor']['Response'].get('status',0)>=400 for d in all_details)
    entry['hypothetical_aggregate_cost_per_success_usd']=(sum(cost_hour.values())*duration/3600+sum(r['response_bytes'] for r in runs)/(1<<30)*.01)/len(successful) if successful else None
    if details:
        mean_cpu=sum(metric(['supervisor','CPUUsageMicros']))/len(details)/1e6
        mean_wall=statistics.mean(metric(['total_internal_ns']))/1e9
        rss=max(metric(['executor_rss_bytes']))
        memory_slots=min(1,(256<<20)//rss) if rss else 0
        cpu_ceiling=.5*.7/mean_cpu if mean_cpu else None
        slot_ceiling=memory_slots/mean_wall if mean_wall else None
        entry['illustrative_capacity']={'cpu_rps_at_70_percent_of_half_core':cpu_ceiling,'memory_and_concurrency_rps':slot_ceiling,'lower_rps':min(cpu_ceiling,slot_ceiling) if cpu_ceiling and slot_ceiling else None,'production_tenant_quota_rps':2,'note':'preliminary estimates from success-only means; validate sustained workload; RSS is not precise per-request memory'}
    report[name]=entry
report['_method']={'percentile':'floor((n-1)*p) empirical order statistic; small samples do not establish a tail SLO','uncertainty':'2000 bootstrap resamples of five trial means, seed 8; short trials and shared hardware limit inference','cost_hour_usd':cost_hour,'network_usd_per_GiB_response_payload':.01,'cost_limits':'hypothetical allocations, not current provider quotes; total VM idle is allocated by scenario; no billing claim','latency':'component percentiles do not add; scheduled latency includes send delay, dropped arrivals remain outcomes','memory':'RSS is process-level and guest memory is observed boundary size, not attribution or a sampled true peak'}
(root/'summary.json').write_text(json.dumps(report,indent=2)+'\n')
for name,e in report.items():
    if name.startswith('_'):continue
    print(name,e['outcomes'],'p99-ms',e['latency_all_sent_ns']['p99']/1e6,'success-rps',round(e['throughput_success_per_second']['mean'],3))
