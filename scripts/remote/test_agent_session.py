"""Local pipes, temporary archives and mocked cleanup only; no SSH or sudo."""
import gzip
import base64
import hashlib
import io
import json
import os
import pathlib
import shutil
import sys
import tarfile
import tempfile
import time
import unittest
from unittest import mock
from test_host_agent import agent
from test_regional_hosts import harness

OWNER = '1' * 32

class FramingTest(unittest.TestCase):
    def pipe(self, data):
        read, write = os.pipe()
        source = os.fdopen(read, 'rb')
        self.addCleanup(source.close)
        self.addCleanup(os.close, write)
        os.write(write, data)
        return source

    def test_coalesced_and_partial_frames(self):
        source = self.pipe(b'{}\n{}\n')
        pending = bytearray()
        self.assertEqual(agent.read_frame(source, pending, .1, .03), b'{}\n')
        self.assertEqual(agent.read_frame(source, pending, .1, .03), b'{}\n')
        source = self.pipe(b'{')
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            agent.read_frame(source, bytearray(), .1, .03)
        self.assertLess(time.monotonic() - started, .3)

    def test_frame_size_and_partial_eof(self):
        with mock.patch.object(agent, 'MAX_MESSAGE', 16):
            with self.assertRaises(ValueError):
                agent.read_frame(self.pipe(b'x' * 17), bytearray(), .1, .03)
        read, write = os.pipe()
        os.write(write, b'{')
        os.close(write)
        with os.fdopen(read, 'rb') as source, self.assertRaises(EOFError):
            agent.read_frame(source, bytearray(), .1, .03)

    def test_session_expiry_inside_action_cannot_be_swallowed(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            events = []
            def action(scope, request):
                events.append(request['action'])
                if request['action'] == 'cleanup':
                    shutil.rmtree(scope)
                    return {'clean': True}
                time.sleep(3)
            started = time.monotonic()
            with mock.patch.object(agent, 'action', side_effect=action), self.assertRaises(agent.SessionExpired):
                agent.serve(root, self.pipe(b'{"action":"run"}\n'), io.BytesIO(), OWNER, lifetime=1, idle=.1)
            self.assertLess(time.monotonic() - started, 2)
            self.assertEqual(events, ['run', 'cleanup'])
            self.assertFalse(root.exists())

    def test_eof_after_staging_and_run_always_attempts_cleanup(self):
        for operation in ['archive_chunk', 'run']:
            with self.subTest(operation=operation), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
                read, write = os.pipe()
                os.write(write, json.dumps({'action': operation}).encode() + b'\n')
                os.close(write)
                events = []
                def action(scope, request):
                    events.append(request['action'])
                    if request['action'] == 'cleanup':
                        shutil.rmtree(scope)
                    return {'ok': True}
                with os.fdopen(read, 'rb') as source, mock.patch.object(agent, 'action', side_effect=action):
                    agent.serve(root, source, io.BytesIO(), OWNER, idle=.05)
                self.assertEqual(events, [operation, 'cleanup'])
                self.assertFalse(root.exists())

    def test_existing_root_and_foreign_owner_never_adopted(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            root.mkdir()
            sentinel = root / 'host-agent.py'
            sentinel.write_text('do not execute or remove')
            with self.assertRaises(FileExistsError):
                agent.serve(root, io.BytesIO(), io.BytesIO(), OWNER)
            with self.assertRaises(ValueError):
                agent.recover(root, OWNER)
            (root / '.agent-owner').write_text('2' * 32)
            with self.assertRaises(ValueError):
                agent.recover(root, OWNER)
            self.assertEqual(sentinel.read_text(), 'do not execute or remove')

class ArchiveTest(unittest.TestCase):
    def archive(self, root, name, kind=tarfile.REGTYPE, size=3):
        path = root / 'package.tar.gz'
        entry = tarfile.TarInfo(name)
        entry.type = kind
        entry.linkname = '/etc/passwd' if kind != tarfile.REGTYPE else ''
        entry.size = size if kind == tarfile.REGTYPE else 0
        if kind == tarfile.REGTYPE and size > 3:
            # Deliberately truncated oversized member: recent Python rejects
            # constructing this malformed fixture through TarFile.addfile.
            with gzip.open(path, 'wb') as output:
                output.write(entry.tobuf())
        else:
            with tarfile.open(path, 'w:gz') as output:
                output.addfile(entry, io.BytesIO(b'abc') if kind == tarfile.REGTYPE else None)
        return hashlib.sha256(path.read_bytes()).hexdigest()

    def test_digest_traversal_links_and_expansion_are_rejected(self):
        for name, kind, size in [('../outside', tarfile.REGTYPE, 3), ('/etc/hosts', tarfile.REGTYPE, 3),
                                 ('bin/worker', tarfile.SYMTYPE, 3), ('bin/worker', tarfile.LNKTYPE, 3),
                                 ('bin/worker', tarfile.REGTYPE, (64 << 20) + 1)]:
            with self.subTest(name=name, kind=kind), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                digest = self.archive(root, name, kind, size)
                with self.assertRaises(ValueError):
                    agent.unpack(root, digest)
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            self.archive(root, 'bin/worker')
            with self.assertRaises(ValueError):
                agent.unpack(root, '0' * 64)
            self.assertFalse((root / 'bin/worker').exists())

    def test_chunks_offset_size_total_and_valid_unpack(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            request = {'action': 'archive_chunk', 'offset': 0, 'data': base64.b64encode(b'abc').decode()}
            self.assertEqual(agent.action(root, request), {'offset': 3})
            with self.assertRaises(ValueError):
                agent.action(root, request)
            with mock.patch.object(agent, 'MAX_ARCHIVE', 4), self.assertRaises(ValueError):
                agent.action(root, {**request, 'offset': 3})
            with self.assertRaises(ValueError):
                agent.action(root, {**request, 'offset': 3, 'data': base64.b64encode(b'x' * ((512 << 10) + 1)).decode()})
            (root / 'package.tar.gz').unlink()
            digest = self.archive(root, 'bin/worker')
            self.assertTrue(agent.unpack(root, digest)['unpacked'])
            self.assertEqual((root / 'bin/worker').read_bytes(), b'abc')

class TransportTest(unittest.TestCase):
    def session(self, code):
        session = harness.AgentSession([sys.executable, '-u', '-c', code])
        self.addCleanup(session.close)
        return session

    def test_partial_writes_and_fragmented_response(self):
        session = self.session("import sys,json,os; json.loads(sys.stdin.readline()); [os.write(1,bytes([b])) for b in b'{\"ok\":true}\\n']")
        write = os.write
        with mock.patch.object(harness.os, 'write', side_effect=lambda fd, data: write(fd, data[:7])):
            self.assertEqual(session.exchange({'action': 'hello', 'data': 'x' * 100}, 2), {'ok': True})

    def test_malformed_response_eof_and_deadline_close_stream(self):
        for code, error, timeout in [("import sys;sys.stdin.readline();print('invalid')", ValueError, 2),
                                     ("import sys;sys.stdin.readline()", EOFError, 2),
                                     ("import sys,time;sys.stdin.readline();time.sleep(.3)", TimeoutError, .1)]:
            with self.subTest(code=code):
                session = self.session(code)
                with self.assertRaises(error):
                    session.exchange({'action': 'run'}, timeout)
                self.assertTrue(session.closed)
        session = self.session("import sys;sys.stdin.read()")
        with self.assertRaises(ValueError):
            session.exchange({'data': 'x' * (2 << 20)}, .1)

    def test_staging_uses_one_session_and_absolute_budget(self):
        host = harness.Host('unused', 'unused', '/unused', '/var/lib/rooklet-phase11-1234567890abcdef', lambda *args, **kw: None)
        session = mock.Mock()
        session.exchange.return_value = {'ready': True, 'uid': 0, 'root': host.root}
        with tempfile.NamedTemporaryFile() as archive:
            archive.write(b'abc'); archive.flush()
            with mock.patch.object(harness, 'AgentSession', return_value=session) as factory, mock.patch.object(harness.time, 'monotonic', side_effect=[0, 1, 181]):
                with self.assertRaises(TimeoutError):
                    host.upload(pathlib.Path(archive.name))
                self.assertEqual(factory.call_count, 1)
                self.assertEqual(session.exchange.call_count, 1)
                self.assertTrue(host.staged)

class RecoveryTest(unittest.TestCase):
    def test_marker_write_failure_cleans_exclusively_created_root(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            with mock.patch.object(pathlib.Path, 'write_text', side_effect=OSError('synthetic disk failure')):
                with self.assertRaises(OSError):
                    agent.serve(root, io.BytesIO(), io.BytesIO(), OWNER)
            self.assertFalse(root.exists())

    def test_disconnect_recovery_retains_only_proof_then_finishes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            root.mkdir()
            (root / '.agent-owner').write_text(OWNER)
            (root / 'private.key').write_text('synthetic secret')
            groups = pathlib.Path(directory) / 'groups'
            group = groups / root.name
            group.mkdir(parents=True)
            (group / 'cgroup.kill').write_text('')
            (group / 'cgroup.events').write_text('populated 0')
            path_type = pathlib.Path
            original_rmdir = pathlib.Path.rmdir
            def redirect(value):
                return groups if value == '/sys/fs/cgroup' else path_type(value)
            def remove_fake_group(path):
                # Real cgroup pseudo-files do not prevent rmdir; emulate that on disk.
                if path == group:
                    for child in path.iterdir():
                        child.unlink()
                return original_rmdir(path)
            with mock.patch.object(agent.pathlib, 'Path', side_effect=redirect), mock.patch.object(agent, 'snapshot', return_value={}):
                result = agent.action(root, {'action': 'cleanup'})
                self.assertFalse(result['clean'])
                self.assertTrue(result['private_state_removed'])
                self.assertTrue(result['ownership_marker_retained'])
                self.assertEqual(list(root.iterdir()), [root / '.agent-owner'])
                # A new agent has no in-memory ownership: the marker authorizes recovery.
                with mock.patch.object(path_type, 'rmdir', remove_fake_group):
                    recovered = agent.recover(root, OWNER)
                self.assertTrue(recovered['clean'])
                self.assertFalse(root.exists())
                self.assertFalse(group.exists())

    def test_orphan_group_without_proof_is_not_touched(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            groups = pathlib.Path(directory) / 'groups'
            group = groups / root.name
            group.mkdir(parents=True)
            path_type = pathlib.Path
            with mock.patch.object(agent.pathlib, 'Path', side_effect=lambda value: groups if value == '/sys/fs/cgroup' else path_type(value)):
                result = agent.recover(root, OWNER)
            self.assertFalse(result['clean'])
            self.assertEqual(result['failures'], ['ownership_unverified'])
            self.assertTrue(group.exists())


class PermissionTest(unittest.TestCase):
    def test_restrictive_umask_keeps_public_traversal_and_private_state(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory) / 'rooklet-phase11-1234567890abcdef'
            read, write = os.pipe()
            os.write(write, b'{"action":"hello"}\n')
            os.close(write)
            original_action = agent.action
            def inspect(scope, request):
                if request['action'] == 'cleanup':
                    shutil.rmtree(scope)
                    return {'clean': True}
                original_action(scope, request)
                archive = scope / 'package.tar.gz'
                with tarfile.open(archive, 'w:gz') as package:
                    entry = tarfile.TarInfo('bin')
                    entry.type = tarfile.DIRTYPE
                    package.addfile(entry)
                    for name in ['bin/blobstore', 'artifacts/bundle.json']:
                        entry = tarfile.TarInfo(name)
                        entry.size = 3
                        package.addfile(entry, io.BytesIO(b'abc'))
                agent.unpack(scope, hashlib.sha256(archive.read_bytes()).hexdigest())
                original_action(scope, {'action': 'write', 'path': 'state/private.key',
                                        'data': base64.b64encode(b'synthetic').decode()})
                for public in [scope, scope / 'bin', scope / 'artifacts']:
                    self.assertEqual(public.stat().st_mode & 0o777, 0o755)
                    self.assertTrue(public.stat().st_mode & 0o001, 'UID65534 requires other-search permission')
                self.assertEqual((scope / 'bin/blobstore').stat().st_mode & 0o777, 0o755)
                for private in [scope / 'agent', scope / 'state']:
                    self.assertEqual(private.stat().st_mode & 0o777, 0o700)
                for private in [scope / '.agent-owner', scope / 'state/private.key']:
                    self.assertEqual(private.stat().st_mode & 0o777, 0o600)
                return {'ok': True}
            output = io.BytesIO()
            previous = os.umask(0o027)
            try:
                with os.fdopen(read, 'rb') as source, mock.patch.object(agent, 'action', side_effect=inspect):
                    agent.serve(root, source, output, OWNER)
            finally:
                os.umask(previous)
            # serve intentionally turns action exceptions into error responses.
            # Assert outside its handler so a mode assertion cannot be swallowed.
            replies = [json.loads(line) for line in output.getvalue().splitlines()]
            self.assertEqual(replies[0], {'ok': True})
            self.assertFalse(root.exists())

    def test_permission_regression_rejects_missing_directory_chmod(self):
        chmod = pathlib.Path.chmod
        def omit_directory_chmod(path, mode, *args, **kwargs):
            if not path.is_dir():
                return chmod(path, mode, *args, **kwargs)
        result = unittest.TestResult()
        with mock.patch.object(pathlib.Path, 'chmod', omit_directory_chmod):
            PermissionTest('test_restrictive_umask_keeps_public_traversal_and_private_state').run(result)
        self.assertEqual(len(result.failures), 1)
        self.assertEqual(result.errors, [])
        self.assertIn("'error': 'AssertionError'", result.failures[0][1])
