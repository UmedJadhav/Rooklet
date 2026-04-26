#!/usr/bin/env python3
"""Summarize exact measured samples; never discard failed/partial runs."""
import hashlib,json,math,re,sys
from collections import defaultdict
for path in sys.argv[1:]:
    data=open(path,'rb').read();text=data.decode();samples=defaultdict(list)
    for mode,micros in re.findall(r'healthy trial=\d+ mode=(\w+) sample=\d+.*?wall_us=(\d+)',text):
        samples[mode].append(int(micros))
    out={'source':path,'sha256':hashlib.sha256(data).hexdigest(),'failed':'--- FAIL:' in text,'modes':{}}
    for mode,values in sorted(samples.items()):
        values.sort()
        out['modes'][mode]={'completed_samples':len(values),'p50_us':values[math.ceil(.5*len(values))-1],'p95_us':values[math.ceil(.95*len(values))-1],'p99_us':values[math.ceil(.99*len(values))-1],'max_recorded_us':max(values)}
    out['failed_healthy_envelope_seconds']=re.findall(r'healthy exceeded preliminary 1s envelope ([0-9.]+)s',text)
    out['overlap_groups']=len(re.findall(r'overlap trial=\d+ mode=(?!baseline)\w+ .*overlapping=[1-9]\d*',text))
    print(json.dumps(out,sort_keys=True))
