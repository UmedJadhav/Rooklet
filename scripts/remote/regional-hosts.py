"""Actual two-host test harness. Existing SSH masters only; no password argument.
Management uses an owned SSH forward; replica/RPC/snapshot traffic crosses the
private host network directly with mTLS. Hostnames do not establish geography.
"""
import argparse
import base64
import contextlib
import datetime
import hashlib
import http.client
import json
import os
import pathlib
import secrets
import shlex
import socket
import ssl
import subprocess
import tarfile
import tempfile
import time
import selectors
REPO = pathlib.Path(__file__).resolve().parents[2]

def command(args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)

def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]

class AgentSession:
    """One bounded request/reply stream; a broken stream is never replayed."""
    def __init__(self, argv):
        self.errors = tempfile.TemporaryFile()
        self.process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                        stderr=self.errors, bufsize=0)
        os.set_blocking(self.process.stdin.fileno(), False)
        os.set_blocking(self.process.stdout.fileno(), False)
        self.closed = False

    def exchange(self, request, timeout):
        payload = json.dumps(request).encode() + b'\n'
        if len(payload) > 2 << 20:
            raise ValueError('agent request exceeds frame limit')
        if self.closed:
            raise RuntimeError('agent session closed')
        deadline = time.monotonic() + timeout
        sent = 0
        response = bytearray()
        try:
            with selectors.DefaultSelector() as ready:
                ready.register(self.process.stdin, selectors.EVENT_WRITE)
                ready.register(self.process.stdout, selectors.EVENT_READ)
                while True:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise TimeoutError('agent request deadline')
                    for key, _ in ready.select(remaining):
                        if key.fileobj is self.process.stdin:
                            sent += os.write(key.fd, payload[sent:sent + 65536])
                            if sent == len(payload):
                                ready.unregister(self.process.stdin)
                        else:
                            chunk = os.read(key.fd, 65536)
                            if not chunk:
                                raise EOFError('agent response interrupted; operation outcome unverified')
                            response.extend(chunk)
                            if len(response) > 8 << 20:
                                raise ValueError('agent response exceeds frame limit')
                            if b'\n' in response:
                                if sent != len(payload) or not response.endswith(b'\n') or response.count(b'\n') != 1:
                                    raise ValueError('malformed agent response frame')
                                result = json.loads(response)
                                if not isinstance(result, dict):
                                    raise ValueError('invalid agent response')
                                return result
        except Exception:
            self.close()
            raise

    def close(self):
        if self.closed:
            return
        self.closed = True
        self.process.stdin.close()
        try:
            self.process.wait(timeout=15)
        except subprocess.TimeoutExpired:
            self.process.kill()
            self.process.wait(timeout=5)
        finally:
            self.process.stdout.close()
            self.errors.close()

class Host:

    def __init__(self, address, user, master, root, emit):
        self.address = address
        self.user = user
        self.master = master
        self.root = root
        self.emit = emit
        self.forwards = []
        self.staged = False
        self.session = None
        self.owner = secrets.token_hex(16)

    def ssh(self, *args):
        return ['ssh', '-S', self.master, '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=5', *args, self.user + '@' + self.address]

    def shell(self, script, data=None, timeout=30):
        try:
            return command(self.ssh() + [script], input=data, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout).stdout
        except subprocess.CalledProcessError as error:
            self.emit('ssh_failure', host=self.address, exit=error.returncode,
                      diagnostic=error.stderr[-4096:].decode(errors='replace'))
            raise

    def agent(self, action, request_budget=None, **fields):
        request = {'action': action, **fields}
        if self.session is None:
            raise RuntimeError('agent session unavailable')
        out = self.session.exchange(request, request_budget if request_budget is not None else fields.get('timeout', 35) + 10)
        if 'error' in out:
            raise RuntimeError('host agent ' + action + ' failed: ' + out['error'])
        return out

    def upload(self, archive):
        self.staged = True
        source = (REPO / 'scripts/remote/host-agent.py').read_text()
        remote = 'sudo -n python3 -u -c ' + shlex.quote(source) + ' ' + shlex.quote(self.root) + ' --serve ' + self.owner
        self.session = AgentSession(self.ssh() + [remote])
        deadline = time.monotonic() + 180
        def stage(action, **fields):
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError('archive staging deadline')
            return self.agent(action, request_budget=min(45, remaining), **fields)
        ready = stage('hello')
        if ready.get('root') != self.root or ready.get('uid') != 0 or not ready.get('ready'):
            raise RuntimeError('invalid privileged agent identity')
        digest = hashlib.sha256()
        offset = 0
        with archive.open('rb') as stream:
            while True:
                chunk = stream.read(512 << 10)
                if not chunk:
                    break
                digest.update(chunk)
                reply = stage('archive_chunk', offset=offset, data=base64.b64encode(chunk).decode())
                offset += len(chunk)
                if reply.get('offset') != offset:
                    raise RuntimeError('archive acknowledgement mismatch')
        stage('unpack', sha256=digest.hexdigest())
        self.emit('host_setup', host=self.address, privilege_sessions=1, **stage('setup'))

    def write(self, path, data, blob=False):
        if isinstance(data, (dict, list)):
            data = json.dumps(data).encode()
        if isinstance(data, str):
            data = data.encode()
        self.agent('write', path=path, data=base64.b64encode(data).decode(), blob=blob)

    def start(self, name, binary, args, env=None, unprivileged=False):
        self.agent('start', name=name, binary=binary, args=args, env=env or {}, unprivileged=unprivileged)

    def stop(self, name):
        self.agent('stop', name=name)

    def port(self, network=False):
        return self.agent('port', host=self.address if network else '127.0.0.1')['port']

    def forward(self, port, target='127.0.0.1'):
        local = free_port()
        spec = f'127.0.0.1:{local}:{target}:{port}'
        command(self.ssh('-O', 'forward', '-L', spec), stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
        self.forwards.append(spec)
        return local

    def cleanup(self):
        errors = []
        for spec in self.forwards:
            try:
                command(self.ssh('-O', 'cancel', '-L', spec), stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
            except Exception as e:
                errors.append(type(e).__name__)
        self.forwards = []
        if self.staged:
            # Recovery is independent of installed agent files and validates the
            # exclusive run marker before touching state. It never adopts a root.
            source = (REPO / 'scripts/remote/host-agent.py').read_text()
            script = ('sudo -n python3 -u -c ' + shlex.quote(source) + ' ' +
                      shlex.quote(self.root) + ' --recover ' + self.owner)
            result = None
            if self.session is not None and not self.session.closed:
                try:
                    result = self.agent('cleanup')
                except Exception as error:
                    self.emit('cleanup_stream_failure', host=self.address, error=type(error).__name__)
                    self.session.close()
            if result is None:
                result = json.loads(self.shell(script, timeout=35))
            if not isinstance(result.get('clean'), bool):
                raise RuntimeError('invalid cleanup response; ownership remains pending')
            self.staged = not result['clean']
            self.emit('cleanup', host=self.address, **result)
            if not result['clean']:
                errors.append('scoped_cleanup_failed')
        if not self.staged and self.session is not None:
            self.session.close()
            self.session = None
        if errors:
            raise RuntimeError('cleanup failed: ' + ','.join(errors))

def build(directory, emit):
    require_tls13()
    pkg = directory / 'package'
    (pkg / 'bin').mkdir(parents=True)
    (pkg / 'artifacts').mkdir()
    env = {**os.environ, 'GOTOOLCHAIN': 'local', 'GOOS': 'linux', 'GOARCH': 'amd64', 'CGO_ENABLED': '0'}
    with (directory / 'build.log').open('w') as log:
        command(['make', 'toolchain'], cwd=REPO, stdout=log, stderr=log)
        names = ['controlplane', 'blobstore', 'identityadmin', 'executor', 'validator', 'localdemo', 'gateway', 'worker', 'snapshotproxy', 'drainworker']
        command(['go', 'build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w', '-o', str(pkg / 'bin/') + '/'] + ['./cmd/' + n for n in names], cwd=REPO, env=env, stdout=log, stderr=log)
        legacy = directory / 'legacy'
        legacy.mkdir()
        archive = command(['git', 'archive', '8299981fb274edd48918b9037c61d287b8b98223', 'cmd', 'internal', 'abi', 'sdk', 'go.mod', 'go.sum'], cwd=REPO, stdout=subprocess.PIPE).stdout
        command(['tar', '-xf', '-', '-C', str(legacy)], input=archive)
        command(['go', 'build', '-trimpath', '-buildvcs=false', '-ldflags=-s -w', '-o', str(pkg / 'bin/legacy-gateway'), './cmd/gateway'], cwd=legacy, env=env, stdout=log, stderr=log)
        env.update(GOOS='wasip1', GOARCH='wasm')
        for fixture in ['hostile', 'model']:
            command(['go', 'build', '-trimpath', '-buildvcs=false', '-o', str(pkg / 'artifacts' / f'{fixture}.wasm'), './labs/fixtures/' + fixture], cwd=REPO, env=env, stdout=log, stderr=log)
    (pkg / 'artifacts/bundle.json').write_bytes((REPO / 'models/sensor-v1/bundle.json').read_bytes())
    (pkg / 'host-agent.py').write_bytes((REPO / 'scripts/remote/host-agent.py').read_bytes())
    manifest = {'source': command(['git', 'rev-parse', 'HEAD'], cwd=REPO, stdout=subprocess.PIPE, text=True).stdout.strip(), 'dirty': command(['git', 'status', '--short'], cwd=REPO, stdout=subprocess.PIPE, text=True).stdout, 'toolchain': command(['go', 'version'], stdout=subprocess.PIPE, text=True).stdout.strip(), 'target': 'linux/amd64 CGO_ENABLED=0', 'flags': '-trimpath -buildvcs=false -ldflags=-s -w', 'legacy_source': '8299981fb274edd48918b9037c61d287b8b98223', 'sha256': {str(p.relative_to(pkg)): hashlib.sha256(p.read_bytes()).hexdigest() for p in pkg.rglob('*') if p.is_file()}}
    (pkg / 'source.txt').write_text(json.dumps(manifest, indent=2) + '\n')
    archive = directory / 'package.tar.gz'
    with tarfile.open(archive, 'w:gz') as out:
        for p in pkg.iterdir():
            out.add(p, arcname=p.name)
    emit('build', package_bytes=archive.stat().st_size, **manifest)
    return (archive, pkg)

def certificates(directory, addresses):
    tls = directory / 'tls'
    tls.mkdir()
    quiet = {'stdout': subprocess.DEVNULL, 'stderr': subprocess.DEVNULL}
    # LibreSSL defaults to explicit EC parameters and SHA1, which Go rejects.
    # Select named curves and SHA256 for both the CA and every service leaf.
    # Demo-only validity allowance for measured laptop/VM clock differences.
    issued = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0)
    not_before = issued - datetime.timedelta(minutes=15)
    not_after = issued + datetime.timedelta(days=1)
    dates = ['-startdate', not_before.strftime('%y%m%d%H%M%SZ'), '-enddate', not_after.strftime('%y%m%d%H%M%SZ')]
    (tls / 'validity.json').write_text(json.dumps({'issued': issued.timestamp(), 'not_before': not_before.timestamp(), 'not_after': not_after.timestamp(), 'backdate_seconds': 900}))
    (tls / 'index').write_text('')
    (tls / 'serial').write_text(secrets.token_hex(15) + '\n')
    cfg = tls / 'ca.cnf'
    cfg.write_text('[ca]\ndefault_ca=demo\n[demo]\ndatabase=' + str(tls / 'index') + '\nserial=' + str(tls / 'serial') + '\nnew_certs_dir=' + str(tls) + '\ndefault_md=sha256\npolicy=identity\n[identity]\ncommonName=supplied\n')
    req = tls / 'req.cnf'
    ext = tls / 'ext.cnf'
    for name in ['ca', 'control', 'gateway', 'worker-home', 'worker-away', 'snapshot', 'blob-home', 'blob-away']:
        req.write_text('[req]\nprompt=no\ndistinguished_name=dn\n[dn]\nCN=' + ('Rooklet ephemeral two-host test' if name == 'ca' else name) + '\n')
        key, csr, crt = (tls / (name + suffix) for suffix in ['.key', '.csr', '.crt'])
        command(['openssl', 'req', '-new', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:P-256', '-pkeyopt', 'ec_param_enc:named_curve', '-sha256', '-nodes', '-config', str(req), '-keyout', str(key), '-out', str(csr)], **quiet)
        extensions = 'basicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,digitalSignature\n' if name == 'ca' else 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature\nextendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:' + name + ',IP:127.0.0.1' + ''.join(',IP:' + address for address in addresses) + '\n'
        ext.write_text('[v3]\n' + extensions + 'subjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid:always\n')
        signer = ['-selfsign'] if name == 'ca' else ['-cert', str(tls / 'ca.crt')]
        command(['openssl', 'ca', '-batch', '-notext', '-config', str(cfg), '-keyfile', str(tls / 'ca.key'), *signer, '-md', 'sha256', *dates, '-extfile', str(ext), '-extensions', 'v3', '-in', str(csr), '-out', str(crt)], **quiet)
    return tls

def require_tls13():
    if not ssl.HAS_TLSv1_3:
        raise RuntimeError(f'Python client requires TLS 1.3 support; current SSL library: {ssl.OPENSSL_VERSION}. Use a Python runtime with TLS 1.3 enabled.')

def tls_context(tls, identity=None):
    require_tls13()
    ctx = ssl.create_default_context(cafile=str(tls / 'ca.crt'))
    ctx.minimum_version = ssl.TLSVersion.TLSv1_3
    if identity:
        ctx.load_cert_chain(str(tls / (identity + '.crt')), str(tls / (identity + '.key')))
    return ctx

class API:

    def __init__(self, host, port, ctx, emit):
        self.host = host
        self.port = port
        self.ctx = ctx
        self.emit = emit
        self.seq = 0

    def call(self, method, path, token='', body=None, want=200, record=True):
        data = body if isinstance(body, bytes) else json.dumps(body).encode() if body is not None else None
        self.seq += 1
        start = time.monotonic_ns()
        connection = http.client.HTTPSConnection(self.host, self.port, context=self.ctx, timeout=35)
        if record:
            self.emit('http_start', method=method, path=path)
        try:
            connection.request(method, path, body=data, headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json', 'X-Tenant-ID': 'remote-a', 'X-Project-ID': 'project', 'Idempotency-Key': 'remote-' + str(self.seq), 'X-Rooklet-Runtime': 'regional-v1-wazero-1.12.0'})
            response = connection.getresponse()
            raw = response.read(30 << 20)
            status = response.status
            fields = {'status': status, 'duration_ns': time.monotonic_ns() - start, 'release': response.getheader('X-Release-ID'), 'worker': response.getheader('X-Worker-ID'), 'attempt': response.getheader('X-Attempt-ID'), 'invocation': response.getheader('X-Invocation-ID')}
            if record:
                self.emit('http', method=method, path=path, **fields)
            if status != want:
                raise RuntimeError(f'{method} {path} status={status} expected={want}; outcome retained')
            return (json.loads(raw) if raw and response.getheader('Content-Type', '').startswith('application/json') else raw, fields)
        except Exception as error:
            if record:
                self.emit('http_failure', method=method, path=path, error=type(error).__name__)
            raise
        finally:
            connection.close()

def wait_tls(host, port, ctx, seconds=25):
    # An SSH forward accepts TCP before its remote target is listening. Prove
    # authenticated TLS readiness without retrying any application mutation.
    until = time.monotonic() + seconds
    last_error = None
    while True:
        remaining = until - time.monotonic()
        if remaining <= 0:
            raise TimeoutError(f'TLS readiness expired for {host}:{port}') from last_error
        connection = http.client.HTTPSConnection(host, port, context=ctx, timeout=min(1, remaining))
        try:
            connection.connect()
            return
        except ssl.SSLCertVerificationError:
            raise
        except OSError as error:
            last_error = error
        finally:
            connection.close()
        time.sleep(min(0.2, max(0, until - time.monotonic())))

def wait_port(host, port, seconds=25):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        try:
            with socket.create_connection((host, port), timeout=0.5):
                return
        except OSError:
            time.sleep(0.2)
    raise RuntimeError('service did not open owned test port')

def check_certificate_clocks(hosts, tls, emit):
    validity = json.loads((tls / 'validity.json').read_text())
    for h in hosts:
        local_start = time.time()
        remote_time = int(h.shell('date +%s', timeout=10).decode().strip())
        local_end = time.time()
        emit('certificate_clock', host=h.address, remote_epoch=remote_time, local_start=local_start, local_end=local_end, **validity)
        if not all(validity['not_before'] <= observed < validity['not_after'] for observed in [remote_time, local_start, local_end]):
            raise RuntimeError('demo certificate validity does not cover observed host/client clocks')

def regional(a, b, pkg, tls, emit):
    check_certificate_clocks([a, b], tls, emit)
    root = a.root
    group = '/sys/fs/cgroup/' + pathlib.Path(root).name
    for h in [a, b]:
        for leaf in ['control', 'gateway', 'worker-home', 'snapshot'] if h == a else ['worker-away']:
            for suffix in ['crt', 'key']:
                h.write('state/' + leaf + '.' + suffix, (tls / (leaf + '.' + suffix)).read_bytes())
        h.write('state/ca.crt', (tls / 'ca.crt').read_bytes())
        blob = 'blob-home' if h == a else 'blob-away'
        for suffix in ['crt', 'key']:
            h.write('blob/' + blob + '.' + suffix, (tls / (blob + '.' + suffix)).read_bytes(), blob=True)
        h.write('blob/ca.crt', (tls / 'ca.crt').read_bytes(), blob=True)
    owner = secrets.token_urlsafe(48)
    blob_token = secrets.token_urlsafe(48)
    env = {'ROOKLET_BLOB_TOKEN': blob_token, 'ROOKLET_MOCK_IDENTITIES': json.dumps({owner: 'remote-owner'}), 'ROOKLET_MOCK_KEY': secrets.token_hex(32)}
    ports = {'control': a.port(), 'origin': a.port(), 'homeblob': a.port(True), 'awayblob': b.port(True), 'homeworker': a.port(), 'awayworker': b.port(True), 'snapshot': a.port(True), 'gateway': a.port()}
    for (h, name, port, listen, tlsname) in [(a, 'origin', ports['origin'], '127.0.0.1', None), (a, 'blob-home', ports['homeblob'], a.address, 'blob-home'), (b, 'blob-away', ports['awayblob'], b.address, 'blob-away')]:
        h.agent('mkdir', path='blob/' + name + '-objects', blob=True)
        args = ['-dir', root + '/blob/' + name + '-objects', '-listen', listen + ':' + str(port)]
        if tlsname:
            args += ['-tls-cert', root + '/blob/' + tlsname + '.crt', '-tls-key', root + '/blob/' + tlsname + '.key', '-client-ca', root + '/blob/ca.crt']
        h.start(name, 'blobstore', args, {'ROOKLET_BLOB_TOKEN': blob_token}, True)
    region_config = []
    for (region, host, worker, wp, bp) in [('home-host', a, 'worker-home', ports['homeworker'], ports['homeblob']), ('away-host', b, 'worker-away', ports['awayworker'], ports['awayblob'])]:
        region_config.append({'Name': region, 'Objects': f'https://{host.address}:{bp}', 'ObjectsCA': root + '/state/ca.crt', 'WorkerAddress': ('127.0.0.1' if host == a else host.address) + ':' + str(wp), 'WorkerName': worker, 'Cert': root + '/state/gateway.crt', 'Key': root + '/state/gateway.key', 'CA': root + '/state/ca.crt'})
    a.write('state/regions.json', region_config)
    bootstrap = a.agent('run', binary='identityadmin', name='bootstrap', args=['-identity-db', root + '/state/identity.db', '-metadata-db', root + '/state/meta.db', '-issuer', 'https://rooklet-local-mock.invalid', '-subject', 'remote-owner', '-tenant', 'remote-a', '-project', 'project'])
    assert bootstrap['exit'] == 0
    control_args = ['-local-mock', '-db', root + '/state/meta.db', '-routes', root + '/state/routes.db', '-identity-db', root + '/state/identity.db', '-listen', '127.0.0.1:' + str(ports['control']), '-objects', 'http://127.0.0.1:' + str(ports['origin']), '-validator', root + '/bin/validator', '-cgroup', group + '/validator', '-executor', root + '/bin/executor', '-executor-cgroup', group + '/executor', '-executor-root', root + '/state/executor-roots', '-tls-cert', root + '/state/control.crt', '-tls-key', root + '/state/control.key', '-worker-ca', root + '/state/ca.crt', '-regions', root + '/state/regions.json']
    a.start('control', 'controlplane', control_args, env)
    local = a.forward(ports['control'])
    emit('readiness', service='control', phase='start')
    wait_tls('127.0.0.1', local, tls_context(tls))
    emit('readiness', service='control', phase='ready')
    api = API('127.0.0.1', local, tls_context(tls), emit)
    (token, _) = api.call('POST', '/v1/tokens', owner, {'Purpose': 'management', 'Seconds': 900})
    management = token['token']
    api.call('POST', '/v1/endpoints', management, {'ID': 'endpoint'})
    api.call('PUT', '/v1/endpoints/endpoint/residency', management, {'Home': 'home-host', 'Failover': 'away-host'})
    for (config, value) in [('stable', 'approved'), ('candidate', 'candidate')]:
        api.call('POST', '/v1/versions', management, {'ID': config, 'Kind': 'config', 'Value': json.dumps({'APP_GREETING': value})})
    wasm = (pkg / 'artifacts/hostile.wasm').read_bytes()
    digest = hashlib.sha256(wasm).hexdigest()
    api.call('POST', '/v1/artifacts', management, {'ID': 'code', 'Kind': 'code', 'Digest': digest, 'Size': len(wasm)})
    api.call('PUT', '/v1/artifacts/code/bytes', management, wasm)
    api.call('POST', '/v1/artifacts/code/finalize', management)
    for release in ['stable', 'candidate']:
        api.call('POST', '/v1/releases', management, {'ID': release, 'Endpoint': 'endpoint', 'Artifact': 'code', 'Config': release, 'ABI': 'function-abi-v1'})
    (value, _) = api.call('POST', '/v1/tokens', management, {'Purpose': 'invocation', 'Resource': 'endpoint', 'Seconds': 900})
    invoke_token = value['token']
    a.start('snapshot', 'snapshotproxy', ['-listen', a.address + ':' + str(ports['snapshot']), '-upstream', 'https://127.0.0.1:' + str(ports['control']), '-endpoint', 'endpoint', '-cert', root + '/state/snapshot.crt', '-key', root + '/state/snapshot.key', '-ca', root + '/state/ca.crt', '-peer', 'worker-away'])
    configs = {}
    for (h, worker, region, port) in [(a, 'worker-home', 'home-host', ports['homeworker']), (b, 'worker-away', 'away-host', ports['awayworker'])]:
        host = '127.0.0.1' if h == a else h.address
        source = 'https://127.0.0.1:' + str(ports['control']) if h == a else f"https://{a.address}:{ports['snapshot']}"
        cfg = {'Regional': True, 'Listen': host + ':' + str(port), 'Cert': root + '/state/' + worker + '.crt', 'Key': root + '/state/' + worker + '.key', 'CA': root + '/state/ca.crt', 'ControlName': '127.0.0.1' if h == a else a.address, 'SnapshotURL': source + '/worker/snapshot/endpoint?region=' + region, 'Tenant': 'remote-a', 'Project': 'project', 'Endpoint': 'endpoint', 'WorkerID': worker, 'EpochFile': root + '/state/' + worker + '.epoch', 'GatewayName': 'gateway', 'Executor': root + '/bin/executor', 'ExecutorRoot': root + '/state/executor-roots', 'Cgroup': group + '/region-' + ('0' if h == a else '1'), 'Region': region}
        configs[worker] = cfg
        h.write('state/' + worker + '.json', cfg)
        h.start(worker, 'worker', ['-cluster-config', root + '/state/' + worker + '.json'], {'ROOKLET_INVOCATION_TOKEN': invoke_token})
    home_forward = a.forward(ports['homeworker'])
    emit('readiness', service='worker-home', phase='start')
    wait_tls('127.0.0.1', home_forward, tls_context(tls, 'gateway'))
    emit('readiness', service='worker-home', phase='ready')
    away_forward = b.forward(ports['awayworker'], b.address)
    emit('readiness', service='worker-away', phase='start')
    wait_tls('127.0.0.1', away_forward, tls_context(tls, 'gateway'))
    emit('readiness', service='worker-away', phase='ready')
    generation = 0

    def shift(release, percent, rollback=False, want=200, expected=None):
        nonlocal generation
        (result, _) = api.call('PUT', '/v1/endpoints/endpoint/traffic', management, {'Release': release, 'Percent': percent, 'Expected': generation if expected is None else expected, 'Rollback': rollback}, want)
        if want == 200:
            generation = result['Generation']

    def prepare():
        for release in ['stable', 'candidate']:
            for region in ['home-host', 'away-host']:
                api.call('POST', f'/v1/releases/{release}/regions/{region}/prepare', management)
    shift('stable', 100, want=409)
    prepare()
    shift('stable', 100)
    gateway = {k: v for (k, v) in configs['worker-home'].items() if k not in ['Regional', 'WorkerID', 'EpochFile', 'Executor', 'ExecutorRoot', 'Cgroup']}
    gateway.update(Listen='127.0.0.1:' + str(ports['gateway']), Cert=root + '/state/gateway.crt', Key=root + '/state/gateway.key', Registry=root + '/state/registry.db', Journal=root + '/state/journal.db', Workers=[{'ID': 'worker-home', 'Address': '127.0.0.1:' + str(ports['homeworker']), 'ServerName': 'worker-home', 'Region': 'home-host'}, {'ID': 'worker-away', 'Address': b.address + ':' + str(ports['awayworker']), 'ServerName': 'worker-away', 'Region': 'away-host'}])
    a.write('state/gateway.json', gateway)
    time.sleep(6)
    a.start('gateway', 'gateway', ['-cluster-config', root + '/state/gateway.json'], {'ROOKLET_INVOCATION_TOKEN': invoke_token})
    gp = a.forward(ports['gateway'])
    emit('readiness', service='gateway', phase='start')
    wait_tls('127.0.0.1', gp, tls_context(tls))
    emit('readiness', service='gateway', phase='ready')
    gw = API('127.0.0.1', gp, tls_context(tls), emit)

    def invoke(want=200):
        (result, fields) = gw.call('POST', '/invoke', invoke_token, {'Method': 'GET', 'EscapedPath': '/env'}, want)
        if want == 200:
            expected = 'approved//' if fields['release'] == 'stable' else 'candidate//'
            assert base64.b64decode(result['Body']).decode() == expected
        return fields
    for _ in range(5):
        assert invoke()['worker'] == 'worker-home'
    snapshot_forward = a.forward(ports['snapshot'], a.address)
    replica_forward = b.forward(ports['awayblob'], b.address)
    allowed = API('127.0.0.1', snapshot_forward, tls_context(tls, 'worker-away'), emit)
    allowed.call('GET', '/worker/snapshot/endpoint?region=away-host', invoke_token)
    allowed.call('GET', '/v1/endpoints', invoke_token, want=404)
    API('127.0.0.1', snapshot_forward, tls_context(tls, 'gateway'), emit).call('GET', '/worker/snapshot/endpoint?region=away-host', invoke_token, want=404)
    for (label, host, port) in [('snapshot', '127.0.0.1', snapshot_forward), ('replica', '127.0.0.1', replica_forward)]:
        conn = http.client.HTTPSConnection(host, port, context=tls_context(tls), timeout=3)
        try:
            conn.request('GET', '/')
            conn.getresponse()
            raise AssertionError('unauthenticated TLS accepted')
        except ssl.SSLError as e:
            emit('tls_negative', endpoint=label, error=e.reason)
        finally:
            conn.close()
    emit('pass', check='direct_mtls_snapshot_replica_rpc_and_negative_identity')
    shift('candidate', 25)
    time.sleep(6)
    counts = {'stable': 0, 'candidate': 0}
    for _ in range(24):
        counts[invoke()['release']] += 1
    assert all(counts.values())
    emit('traffic', counts=counts, generation=generation)
    shift('candidate', 50)
    shift('candidate', 75)
    shift('candidate', 100)
    time.sleep(6)
    assert invoke()['release'] == 'candidate'
    shift('stable', 100, True)
    time.sleep(6)
    assert invoke()['release'] == 'stable'
    shift('candidate', 25, want=409, expected=0)
    a.agent('pause', name='snapshot')
    shift('candidate', 25)
    time.sleep(2)
    shift('stable', 100, True)
    a.agent('resume', name='snapshot')
    time.sleep(6)
    a.stop('worker-home')
    time.sleep(6)
    for _ in range(5):
        assert invoke()['worker'] == 'worker-away'
    emit('pass', check='partial_propagation_rollback_and_actual_host_failover', generation=generation)
    a.agent('pause', name='snapshot')
    invoke()
    time.sleep(31)
    invoke(503)
    a.agent('resume', name='snapshot')
    time.sleep(6)
    invoke()
    emit('pass', check='snapshot_partition_security_expiry_and_recovery')
    a.start('worker-home', 'worker', ['-cluster-config', root + '/state/worker-home.json'], {'ROOKLET_INVOCATION_TOKEN': invoke_token})
    time.sleep(6)
    prepare()
    shift('candidate', 25)
    time.sleep(6)
    b.agent('pause', name='blob-away')
    wanted = generation + 1
    until = time.monotonic() + 25
    probes = 0
    while time.monotonic() < until:
        (status, _) = api.call('GET', '/v1/endpoints/endpoint', management)
        if status['Generation'] == wanted:
            generation = wanted
            break
        if probes % 3 == 0:
            invoke()
        probes += 1
        time.sleep(1)
    assert generation == wanted
    until = time.monotonic() + 5
    while True:
        outbox = a.agent('inspect')
        if outbox['undelivered'] == 0 or time.monotonic() >= until:
            break
        time.sleep(0.2)
    emit('outbox_during_replica_stall', **outbox)
    assert outbox['undelivered'] == 0
    b.agent('resume', name='blob-away')
    time.sleep(6)
    assert invoke()['release'] == 'stable'
    emit('pass', check='slow_replica_automatic_rollback_and_maintenance_progress', generation=generation)
    drain = a.agent('run', binary='drainworker', name='drain', args=['-config', root + '/state/gateway.json', '-worker', 'worker-home'])
    assert drain['exit'] == 0
    emit('drain', result=json.loads(drain['log']))
    time.sleep(2)
    assert invoke()['worker'] == 'worker-away'
    b.stop('worker-away')
    b.start('worker-away', 'worker', ['-cluster-config', root + '/state/worker-away.json'], {'ROOKLET_INVOCATION_TOKEN': invoke_token})
    time.sleep(6)
    invoke()
    (health, _) = gw.call('GET', '/health', invoke_token)
    assert health['RouteGeneration'] == generation and all((w['Epoch'] == 2 for w in health['Workers']))
    emit('execution_health', **health)
    emit('pass', check='drain_and_real_remote_restart_epoch')
    (deployment, _) = api.call('GET', '/v1/releases/stable/regions', management)
    emit('deployment', regions=deployment)
    return {'generation': generation, 'topology': 'actual two Ubuntu hosts; geography unverified', 'worker_latency_samples': 'http events with worker and duration_ns'}

def main():
    p = argparse.ArgumentParser()
    p.add_argument('--host-a', required=True)
    p.add_argument('--host-b', required=True)
    p.add_argument('--user', default='phoneperoot')
    p.add_argument('--socket-a', required=True)
    p.add_argument('--socket-b', required=True)
    p.add_argument('--output', type=pathlib.Path, required=True)
    args = p.parse_args()
    require_tls13()
    args.output.mkdir(parents=True, exist_ok=False)
    transcript = (args.output / 'events.jsonl').open('w')

    def emit(kind, **data):
        row = {'kind': kind, 'at': time.time(), **data}
        transcript.write(json.dumps(row) + '\n')
        transcript.flush()
        print(kind, data.get('check', ''), flush=True)
    root = '/var/lib/rooklet-phase11-' + secrets.token_hex(8)
    hosts = [Host(args.host_a, args.user, args.socket_a, root, emit), Host(args.host_b, args.user, args.socket_b, root, emit)]
    okay = False
    errors = []
    try:
        with tempfile.TemporaryDirectory(prefix='rooklet-remote-build-') as temp:
            directory = pathlib.Path(temp)
            try:
                (archive, pkg) = build(directory, emit)
            finally:
                if (directory / 'build.log').exists():
                    (args.output / 'build.log').write_bytes((directory / 'build.log').read_bytes())
            for h in hosts:
                try:
                    info = h.shell('uname -a; cat /etc/os-release; nproc; free -m; df -h /var/lib; cat /proc/loadavg; stat -fc %T /sys/fs/cgroup', timeout=15).decode()
                    emit('host', address=h.address, details=info)
                except Exception as e:
                    emit('host_preflight_failure', address=h.address, error=type(e).__name__)
            hosts[0].upload(archive)
            inherited = hosts[0].agent('run', binary='localdemo', name='inherited', args=[root, '/sys/fs/cgroup/' + pathlib.Path(root).name], env={'ROOKLET_PHASE07': '1', 'ROOKLET_PHASE09': '1', 'ROOKLET_PHASE10': '1', 'ROOKLET_PHASE11': '1'}, timeout=300)
            (args.output / 'inherited.log').write_text(inherited['log'])
            emit('inherited', exit=inherited['exit'])
            hosts[0].cleanup()
            for h in hosts:
                h.upload(archive)
            tls = certificates(directory, [h.address for h in hosts])
            result = regional(*hosts, pkg, tls, emit)
            emit('result', **result)
            okay = inherited['exit'] == 0
    except Exception as e:
        errors.append(type(e).__name__ + ': ' + str(e))
        emit('failure', error=errors[-1])
    finally:
        for h in hosts:
            if h.staged:
                try:
                    diagnostics = h.agent('diagnostics')
                    emit('owned_tasks_before_cleanup', host=h.address, snapshot=diagnostics['tasks'])
                    for (name, content) in diagnostics['logs'].items():
                        import re
                        content = re.sub('(?i)(bearer\\s+|token[=:]\\s*)[^\\s\\"]+', '\\1[REDACTED]', content)
                        (args.output / (h.address + '-' + name)).write_text(content)
                except Exception as e:
                    emit('diagnostics_error', host=h.address, error=type(e).__name__)
            try:
                h.cleanup()
            except Exception as e:
                errors.append('cleanup ' + h.address + ': ' + str(e))
                emit('cleanup_error', error=errors[-1])
            finally:
                if h.session is not None:
                    h.session.close()
        transcript.close()
    (args.output / 'result.json').write_text(json.dumps({'passed': okay and (not errors), 'errors': errors, 'root': root, 'geography': 'unverified'}, indent=2) + '\n')
    return 0 if okay and (not errors) else 1
if __name__ == '__main__':
    raise SystemExit(main())
