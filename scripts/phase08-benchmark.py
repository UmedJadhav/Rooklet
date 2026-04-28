#!/usr/bin/env python3
"""Run trusted fixtures in dedicated existing VM scopes; generate load on macOS."""
import argparse, hashlib, json, os, pathlib, shutil, socket, subprocess, tarfile, tempfile, time, uuid
ROOT=pathlib.Path(__file__).resolve().parents[1]
p=argparse.ArgumentParser();p.add_argument('--cache-only',action='store_true');p.add_argument('--out',default='docs/evidence/phase-08/vm');args=p.parse_args()
OUT=(ROOT/args.out).resolve();OUT.mkdir(parents=True,exist_ok=True)
def run(cmd,**kw):
    return subprocess.run(cmd,check=True,**kw)
def ssh(command,**kw):
    return run(['podman','machine','ssh',command],**kw)
def capture(cmd):return subprocess.check_output(cmd,text=True).strip()
name='rooklet-phase08-'+uuid.uuid4().hex[:12];remote='/tmp/'+name;group='/sys/fs/cgroup/'+name
runtime_scope='/run/rooklet-executor/'+hashlib.sha256((group+'/executors').encode()).hexdigest()+'.lock'
tunnel=None;started=False
with tempfile.TemporaryDirectory(prefix='rooklet-phase08-') as temporary:
    package=pathlib.Path(temporary)
    env=dict(os.environ,GOTOOLCHAIN='local',GOOS='linux',GOARCH='arm64',CGO_ENABLED='0')
    for command in ['executor','perfserver','cachebench']:
        run(['go','build','-trimpath','-buildvcs=false','-o',str(package/command),'./cmd/'+command],cwd=ROOT,env=env)
    run(['go','build','-trimpath','-buildvcs=false','-o',str(package/'loadgen'),'./cmd/loadgen'],cwd=ROOT)
    run(['go','build','-trimpath','-buildvcs=false','-o',str(package/'performance.wasm'),'./labs/fixtures/performance'],cwd=ROOT,env=dict(env,GOOS='wasip1',GOARCH='wasm'))
    run(['openssl','req','-x509','-newkey','rsa:2048','-nodes','-days','1','-subj','/CN=localhost','-addext','subjectAltName=DNS:localhost,IP:127.0.0.1','-keyout',str(package/'key.pem'),'-out',str(package/'cert.pem')],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
    token=os.urandom(32).hex();(package/'token').write_text(token);os.chmod(package/'token',0o600);os.chmod(package/'key.pem',0o600)
    manifest={'scope':{'remote':remote,'cgroup':group,'executor_runtime_scope':runtime_scope},'commit':capture(['git','-C',str(ROOT),'rev-parse','HEAD']),'dirty_paths':capture(['git','-C',str(ROOT),'status','--short']),'go':capture(['go','version']),'generator_os':capture(['uname','-a']),'generator_hardware':capture(['sysctl','-n','machdep.cpu.brand_string','hw.memsize','hw.ncpu']),'engine':'wazero-v1.12.0','guest_compiler_flags':'GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false','placement':'macOS generator -> SSH loopback tunnel -> existing arm64 Linux VM; SAME PHYSICAL MACHINE; no independent-host claim','limits':{'executor_memory_bytes':256<<20,'executor_cpu_cores':.5,'guest_memory_bytes':64<<20,'tenant_concurrency':1,'generator_concurrency':8,'cache_experiment_memory_max':128<<20},'repetitions':5,'warmup':'one invocation retained in startup.json before measured trials; cold changes artifact digest for every request across all trials','hashes':{f:hashlib.sha256((package/f).read_bytes()).hexdigest() for f in ['executor','perfserver','cachebench','loadgen','performance.wasm']}}
    (OUT/'manifest.json').write_text(json.dumps(manifest,indent=2))
    archive=package/'package.tar'
    with tarfile.open(archive,'w') as tar:
        for f in ['executor','perfserver','cachebench','performance.wasm','cert.pem','key.pem','token']:tar.add(package/f,arcname=f)
    try:
        started=True
        with archive.open('rb') as f:ssh(f"mkdir {remote}; chmod 755 {remote}; tar -C {remote} -xf -",stdin=f)
        setup=f"""set -eu
chown root:root {remote}
mkdir {group}
echo '+cpu +memory +pids' > {group}/cgroup.subtree_control
mkdir {group}/service {group}/executors {group}/cache
echo 536870912 > {group}/service/memory.max
echo 0 > {group}/service/memory.swap.max
echo 128 > {group}/service/pids.max
echo 134217728 > {group}/cache/memory.max
echo 0 > {group}/cache/memory.swap.max
echo '+cpu +memory +pids' > {group}/executors/cgroup.subtree_control
(uname -a; lscpu; cat /proc/meminfo; cat /etc/os-release) > {remote}/host.txt
nohup sh -c 'echo $$ > {group}/service/cgroup.procs; echo $$ > {remote}/server.pid; export ROOKLET_BENCH_TOKEN=$(cat {remote}/token); exec {remote}/perfserver -root {remote} -cgroup {group}/executors' > {remote}/server.log 2>&1 < /dev/null &
"""
        ssh('sudo sh -s',input=setup,text=True)
        with (OUT/'host.txt').open('w') as f:ssh(f'cat {remote}/host.txt',stdout=f)
        if not args.cache_only:
            config=json.loads(capture(['podman','machine','inspect']))[0]['SSHConfig']
            with socket.socket() as s:s.bind(('127.0.0.1',0));port=s.getsockname()[1]
            tunnel=subprocess.Popen(['ssh','-N','-o','ExitOnForwardFailure=yes','-o','StrictHostKeyChecking=no','-o','UserKnownHostsFile=/dev/null','-i',config['IdentityPath'],'-p',str(config['Port']),'-L',f'127.0.0.1:{port}:127.0.0.1:18443',config['RemoteUsername']+'@127.0.0.1'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
            time.sleep(1)
            if tunnel.poll() is not None:raise RuntimeError('SSH tunnel failed')
            loadenv=dict(os.environ,ROOKLET_BENCH_TOKEN=token)
            def load(work,rate,count,destination):
                run([str(package/'loadgen'),'-url',f'https://localhost:{port}/','-ca',str(package/'cert.pem'),'-workload',work,'-rate',str(rate),'-count',str(count),'-out',str(destination)],env=loadenv)
            load('noop',1,1,OUT/'startup.json')
            if json.loads((OUT/'startup.json').read_text())['outcomes'].get('success')!=1:raise RuntimeError('executor startup probe failed; inspect raw startup outcome')
            for work in ['empty','noop','json','cpu','allocation','output','cold','inference']:
                for trial in range(5):load(work,2 if work=='cold' else 10,10,OUT/f'{work}-{trial}.json')
            for scenario,rate,count in [('burst',100,100),('idle',1,5)]:
                for trial in range(5):load('noop',rate,count,OUT/f'{scenario}-{trial}.json')
        print('Running adversarial cache trials in 128 MiB memory cgroup',flush=True)
        ssh(f"sudo sh -c 'echo $$ > {group}/cache/cgroup.procs; exec {remote}/cachebench -out {remote}/cache.json -profile {remote}/cache'")
        for filename in ['cache.json','cache.cpu','cache.heap','server.log']:
            with (OUT/filename).open('wb') as f:ssh(f'sudo cat {remote}/{filename}',stdout=f)
        with (OUT/'cache-memory.txt').open('w') as f:ssh(f'sudo cat {group}/cache/memory.peak {group}/cache/memory.events',stdout=f)
    finally:
        if tunnel is not None:tunnel.terminate();tunnel.wait(timeout=10)
        if started:
            cleanup=f"""set -u
cleanup_status=0
if test -f {remote}/server.pid; then
 pid=$(cat {remote}/server.pid)
 if test -r {group}/service/cgroup.procs && grep -Fxq -- "$pid" {group}/service/cgroup.procs; then
  kill -TERM "$pid" 2>/dev/null || true
 fi
 n=0; while test -e {group}/service/cgroup.events && grep -q 'populated 1' {group}/service/cgroup.events && test $n -lt 80; do sleep .1; n=$((n+1)); done
fi
if test -d {group}; then
 echo 1 > {group}/cgroup.kill || cleanup_status=1
 n=0; while grep -q 'populated 1' {group}/cgroup.events && test $n -lt 50; do sleep .1; n=$((n+1)); done
 find {group} -mindepth 1 -depth -type d -exec rmdir {{}} + || cleanup_status=1
 rmdir {group} || cleanup_status=1
fi
# A killed supervisor cannot run its defer. The runtime scope is derived only
# from this unique cgroup root; remove it after dedicated processes are gone.
if test ! -e {group}; then
 rm -rf {runtime_scope}.root {runtime_scope} || cleanup_status=1
 test ! -e {runtime_scope}.root || cleanup_status=1
 test ! -e {runtime_scope} || cleanup_status=1
fi
# Attempt sensitive-state removal even when cgroup retirement failed.
rm -rf {remote} || cleanup_status=1
test ! -e {group} || cleanup_status=1
test ! -e {remote} || cleanup_status=1
if test "$cleanup_status" -eq 0; then
 echo 'PASS dedicated Phase 8 VM scope cleanup verified'
else
 echo 'FAIL dedicated Phase 8 cleanup: inspect scoped resources'
fi
exit "$cleanup_status"
"""
            with (OUT/'cleanup.txt').open('w') as f:ssh('sudo sh -s',input=cleanup,text=True,stdout=f)
