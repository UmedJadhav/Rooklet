"""Narrow run-scoped process/file controller, invoked over an existing SSH master.
Input may contain ephemeral TEST tokens; never print requests or environments.
It never accepts an SSH password, shell snippet, package install or global action.
"""
import base64
import json
import os
import pathlib
import re
import signal
import subprocess
import sys
import time
import shutil
import socket
import hashlib
import tarfile
import select

def scoped_root(value):
    root = pathlib.Path(value)
    if not root.is_absolute() or not re.fullmatch('rooklet-phase11-[a-f0-9]{16}', root.name) or root.is_symlink():
        raise ValueError('invalid owned run root')
    return root

def snapshot(root, group):
    """Read only owned cgroup membership and safe task fields before termination."""
    try:
        result = subprocess.run([str(root / 'bin/localdemo'), '--diagnostics', str(group)],
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                timeout=2, check=True)
        if len(result.stdout) > 131072:
            return {'Unavailable': True, 'Truncated': True}
        return json.loads(result.stdout)
    except Exception as error:
        return {'Unavailable': True, 'error': type(error).__name__}

MAX_MESSAGE = 2 << 20
MAX_ARCHIVE = 128 << 20
BINARIES = {'controlplane', 'blobstore', 'identityadmin', 'executor', 'validator',
            'localdemo', 'gateway', 'worker', 'snapshotproxy', 'drainworker', 'legacy-gateway'}


def unpack(root, expected):
    archive = root / 'package.tar.gz'
    digest = hashlib.sha256()
    with archive.open('rb') as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b''):
            digest.update(chunk)
    if digest.hexdigest() != expected:
        raise ValueError('archive digest mismatch')
    seen = set()
    total = 0
    with tarfile.open(archive, 'r:gz') as package:
        for member in package:
            name = member.name
            allowed_file = name in ('host-agent.py', 'source.txt', 'artifacts/hostile.wasm',
                                    'artifacts/model.wasm', 'artifacts/bundle.json') or name in {'bin/' + n for n in BINARIES}
            if name in seen or len(seen) >= 64:
                raise ValueError('duplicate or excessive archive entries')
            seen.add(name)
            if member.isdir() and name in ('bin', 'artifacts'):
                (root / name).mkdir(mode=0o755)
                (root / name).chmod(0o755)
                continue
            if not member.isfile() or not allowed_file or member.size < 0 or member.size > 64 << 20:
                raise ValueError('unsafe archive entry')
            total += member.size
            if total > 512 << 20:
                raise ValueError('archive expansion limit')
            target = root / name
            target.parent.mkdir(mode=0o755, exist_ok=True)
            target.parent.chmod(0o755)
            with package.extractfile(member) as source, target.open('xb') as output:
                shutil.copyfileobj(source, output, 1 << 20)
            target.chmod(0o755 if name.startswith('bin/') else 0o600)
    archive.unlink()
    return {'unpacked': True, 'bytes': total, 'sha256': expected}


class SessionExpired(BaseException):
    pass


def read_frame(source, pending, idle=300, frame_timeout=30):
    deadline = time.monotonic() + (frame_timeout if pending else idle)
    while True:
        newline = pending.find(b'\n')
        if newline >= 0:
            if newline + 1 > MAX_MESSAGE:
                raise ValueError('oversized message frame')
            line = bytes(pending[:newline + 1])
            del pending[:newline + 1]
            return line
        if len(pending) >= MAX_MESSAGE:
            raise ValueError('oversized message frame')
        remaining = deadline - time.monotonic()
        if remaining <= 0 or not select.select([source], [], [], remaining)[0]:
            raise TimeoutError('agent frame deadline')
        chunk = os.read(source.fileno(), 65536)
        if not chunk:
            if pending:
                raise EOFError('incomplete message frame')
            return None
        if not pending:
            deadline = min(deadline, time.monotonic() + frame_timeout)
        pending.extend(chunk)


def recover(root, owner):
    group = pathlib.Path('/sys/fs/cgroup') / root.name
    if root.exists():
        marker = root / '.agent-owner'
        if marker.is_symlink() or not marker.is_file() or marker.read_text() != owner:
            raise ValueError('run ownership unverified')
    elif group.exists():
        return {'clean': False, 'private_state_removed': True,
                'failures': ['ownership_unverified'], 'counters': {}}
    return action(root, {'action': 'cleanup'})


def serve(root, source, destination, owner, lifetime=1800, idle=300, frame_timeout=30):
    if not re.fullmatch('[a-f0-9]{32}', owner):
        raise ValueError('invalid owner nonce')
    # Never adopt an existing directory, even when its name looks like our run.
    root.mkdir(mode=0o755)
    marker = root / '.agent-owner'
    def expired(*_):
        raise SessionExpired('agent lifetime expired')
    previous = signal.getsignal(signal.SIGALRM)
    try:
        # mkdir's mode is filtered by the caller's umask. These owned package
        # directories must remain traversable by the UID65534 blob process.
        root.chmod(0o755)
        marker.write_text(owner)
        marker.chmod(0o600)
        signal.signal(signal.SIGALRM, expired)
        signal.alarm(lifetime)
        pending = bytearray()
        while True:
            line = read_frame(source, pending, idle, frame_timeout)
            if line is None:
                break
            try:
                result = action(root, json.loads(line))
            except Exception as error:
                result = {'error': type(error).__name__}
            destination.write(json.dumps(result).encode() + b'\n')
            destination.flush()
    finally:
        signal.alarm(0)
        signal.signal(signal.SIGALRM, previous)
        result = action(root, {'action': 'cleanup'})
        try:
            destination.write(json.dumps({'session_cleanup': result}).encode() + b'\n')
            destination.flush()
        except (BrokenPipeError, OSError):
            pass

def action(root, request):
    group = pathlib.Path('/sys/fs/cgroup') / root.name
    state = root / 'agent'
    if request['action'] != 'cleanup':
        state.mkdir(mode=0o700, exist_ok=True)

    def path(name):
        p = root / name
        if p == root / '.agent-owner' or p.is_symlink() or root.resolve() not in p.resolve().parents:
            raise ValueError('outside run root')
        return p

    def name(value):
        if not re.fullmatch('[a-z0-9-]{1,40}', value):
            raise ValueError('invalid service name')
        return value

    def metadata(service):
        return json.loads((state / (name(service) + '.json')).read_text())

    def alive(m):
        try:
            fields = pathlib.Path('/proc/%d/stat' % m['pid']).read_text().split()
            return fields[2] != 'Z' and fields[21] == m['start']
        except FileNotFoundError:
            return False
    op = request['action']
    if op == 'hello':
        return {'ready': True, 'root': str(root), 'uid': os.geteuid()}
    if op == 'archive_chunk':
        data = base64.b64decode(request['data'], validate=True)
        archive = root / 'package.tar.gz'
        size = archive.stat().st_size if archive.exists() else 0
        if not data or len(data) > 512 << 10 or request['offset'] != size or size + len(data) > MAX_ARCHIVE:
            raise ValueError('invalid archive chunk')
        with archive.open('ab') as output:
            output.write(data)
        return {'offset': size + len(data)}
    if op == 'unpack':
        return unpack(root, request['sha256'])
    if op == 'setup':
        group.mkdir()
        (group / 'cgroup.subtree_control').write_text('+cpu +memory +pids')
        for child in ['services', 'executor', 'validator', 'worker-a', 'worker-b', 'region-0', 'region-1']:
            p = group / child
            p.mkdir()
            if child != 'services':
                (p / 'cgroup.subtree_control').write_text('+cpu +memory +pids')
        for (f, v) in [('memory.max', '1073741824'), ('memory.swap.max', '0'), ('pids.max', '128')]:
            (group / 'services' / f).write_text(v)
        return {'group': str(group), 'child_cgroup_kill': (group / 'cgroup.kill').exists(), 'memory_peak': (group / 'memory.peak').exists()}
    if op == 'port':
        with socket.socket() as s:
            s.bind((request.get('host', '127.0.0.1'), 0))
            return {'port': s.getsockname()[1]}
    if op == 'write':
        p = path(request['path'])
        p.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        data = base64.b64decode(request['data'], validate=True)
        if len(data) > 16 << 20:
            raise ValueError('write too large')
        p.write_bytes(data)
        p.chmod(0o600)
        if request.get('blob'):
            if p.relative_to(root).parts[0] != 'blob':
                raise ValueError('invalid blob ownership')
            os.chown(root / 'blob', 65534, 65534)
            os.chown(p, 65534, 65534)
        return {'written': len(data)}
    if op == 'mkdir':
        p = path(request['path'])
        p.mkdir(mode=0o700, parents=True, exist_ok=True)
        if request.get('blob'):
            os.chown(p, 65534, 65534)
        return {'created': True}
    if op in ('run', 'start'):
        binary = request['binary']
        if binary not in ['blobstore', 'identityadmin', 'controlplane', 'worker', 'gateway', 'snapshotproxy', 'localdemo', 'legacy-gateway', 'drainworker']:
            raise ValueError('unsupported binary')
        service = name(request.get('name', binary))
        log = state / (service + '.log')
        if (state / (service + '.json')).exists() and alive(metadata(service)):
            raise ValueError('service already running')
        env = {'PATH': '/usr/bin:/bin', **request.get('env', {})}
        if any(('PASSWORD' in k.upper() for k in env)):
            raise ValueError('password environment forbidden')

        def configure():
            os.setsid()
            (group / 'services' / 'cgroup.procs').write_text(str(os.getpid()))
            if request.get('unprivileged'):
                os.setgroups([])
                os.setgid(65534)
                os.setuid(65534)
        with log.open('ab') as out:
            p = subprocess.Popen([str(root / 'bin' / binary), *request.get('args', [])], env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=out, preexec_fn=configure)
        m = {'pid': p.pid, 'start': pathlib.Path('/proc/%d/stat' % p.pid).read_text().split()[21]}
        (state / (service + '.json')).write_text(json.dumps(m))
        if op == 'run':
            try:
                code = p.wait(timeout=request.get('timeout', 300))
            except subprocess.TimeoutExpired:
                before_kill = snapshot(root, group)
                with log.open('a') as out:
                    out.write('OWNED TASKS BEFORE RUN TIMEOUT KILL '+json.dumps(before_kill)+'\n')
                p.kill()
                p.wait()
                code = 124
            with log.open('rb') as stream:
                stream.seek(max(0, log.stat().st_size - (1 << 20)))
                tail = stream.read(1 << 20).decode(errors='replace')
            return {'exit': code, 'log': tail}
        return {'started': service}
    if op in ('stop', 'pause', 'resume', 'status'):
        m = metadata(request['name'])
        if op == 'status':
            return {'alive': alive(m)}
        if alive(m):
            os.kill(m['pid'], {'stop': signal.SIGTERM, 'pause': signal.SIGSTOP, 'resume': signal.SIGCONT}[op])
            if op == 'stop':
                os.kill(m['pid'], signal.SIGCONT)
                for _ in range(60):
                    if not alive(m):
                        break
                    time.sleep(0.1)
                if alive(m):
                    os.kill(m['pid'], signal.SIGKILL)
        return {'action': op}
    if op == 'diagnostics':
        logs = {}
        for logfile in state.glob('*.log'):
            with logfile.open('rb') as stream:
                stream.seek(max(0, logfile.stat().st_size - 32768))
                logs[logfile.name] = stream.read(32768).decode(errors='replace')
        return {'logs': logs, 'tasks': snapshot(root, group)}
    if op == 'read':
        p = path(request['path'])
        if p.stat().st_size > 16 << 20:
            raise ValueError('read too large')
        return {'data': base64.b64encode(p.read_bytes()).decode()}
    if op == 'inspect':
        import sqlite3
        db = sqlite3.connect('file:' + str(root / 'state/meta.db') + '?mode=ro', uri=True)
        try:
            return {'undelivered': db.execute('SELECT count(*) FROM outbox WHERE delivered=0').fetchone()[0]}
        finally:
            db.close()
    if op == 'cleanup':
        before_kill = snapshot(root, group)
        counters = {}
        failures = []
        try:
            if group.exists():
                for f in ['memory.peak', 'memory.events', 'cpu.stat']:
                    p = group / f
                    counters[f] = p.read_text() if p.exists() else 'unavailable'
                if (group / 'cgroup.kill').exists():
                    (group / 'cgroup.kill').write_text('1')
                else:
                    for p in group.rglob('cgroup.procs'):
                        for pid in p.read_text().split():
                            try:
                                os.kill(int(pid), signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                for _ in range(100):
                    if 'populated 1' not in (group / 'cgroup.events').read_text():
                        break
                    time.sleep(0.1)
                for p in sorted((p for p in group.rglob('*') if p.is_dir()), key=lambda p: len(p.parts), reverse=True):
                    p.rmdir()
                group.rmdir()
        except Exception as e:
            failures.append('cgroup:' + type(e).__name__)
        marker = root / '.agent-owner'
        retain_marker = group.exists() and marker.is_file() and not marker.is_symlink()
        private_removed = False
        try:
            if root.exists():
                if retain_marker:
                    for child in root.iterdir():
                        if child == marker:
                            continue
                        if child.is_dir() and not child.is_symlink():
                            shutil.rmtree(child)
                        else:
                            child.unlink()
                else:
                    shutil.rmtree(root)
            private_removed = not root.exists() or (retain_marker and list(root.iterdir()) == [marker])
        except Exception as e:
            failures.append('state:' + type(e).__name__)
        return {'clean': not root.exists() and (not group.exists()), 'private_state_removed': private_removed,
                'ownership_marker_retained': retain_marker, 'failures': failures, 'counters': counters, 'before_kill': before_kill}
    raise ValueError('unsupported action')
if __name__ == '__main__':
    try:
        assert os.geteuid() == 0
        root = scoped_root(sys.argv[1])
        assert root.parent == pathlib.Path('/var/lib')
        if len(sys.argv) == 4 and sys.argv[2] == '--serve':
            serve(root, sys.stdin.buffer, sys.stdout.buffer, sys.argv[3])
        elif len(sys.argv) == 4 and sys.argv[2] == '--recover':
            print(json.dumps(recover(root, sys.argv[3])), flush=True)
        else:
            request = json.load(sys.stdin)
            print(json.dumps(action(root, request)))
    except (Exception, SessionExpired) as error:
        print(json.dumps({'error': type(error).__name__}), flush=True)
        sys.exit(1)
