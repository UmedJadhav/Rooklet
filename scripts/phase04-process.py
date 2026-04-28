#!/usr/bin/env python3
"""Run the actual gateway binary, including a deliberately blocked stdout sink."""
import concurrent.futures
import http.client
import json
import signal
import select
import subprocess
import tempfile
import time


def request(address):
    conn = http.client.HTTPConnection(address, timeout=4)
    try:
        conn.request('POST', '/invoke', body=b'\x00\xff\x80')
        response = conn.getresponse()
        body = response.read()
        assert response.status == 201, (response.status, body)
        assert body == b'\x00\xff\x80', body
        assert response.getheader('X-Calls') == '1'
    finally:
        conn.close()


def run(blocked, trial):
    with tempfile.TemporaryFile() as logs:
        process = subprocess.Popen(
            ['./bin/gateway', '-listen', '127.0.0.1:0'],
            stdout=subprocess.PIPE if blocked else logs, stderr=subprocess.PIPE,
        )
        try:
            assert select.select([process.stderr], [], [], 10)[0], "startup readiness deadline"
            line = process.stderr.readline().decode()
            assert 'development gateway http://' in line, line
            address = line.split('http://', 1)[1].split('/invoke', 1)[0]
            request(address)  # Compile once under unchanged production budgets.
            requests = 600 if blocked else 3
            with concurrent.futures.ThreadPoolExecutor(max_workers=4) as workers:
                list(workers.map(lambda _: request(address), range(requests)))
            begin = time.monotonic()
            process.send_signal(signal.SIGTERM)
            # Do not call communicate yet: that would unblock the stdout writer.
            code = process.wait(timeout=8)
            elapsed = time.monotonic() - begin
            stdout, stderr = process.communicate(timeout=1)
            assert code == (1 if blocked else 0), (code, stderr.decode())
            if blocked:
                assert b'telemetry flush deadline exceeded' in stderr
            print(json.dumps({'trial': trial, 'blocked_stdout': blocked,
                              'requests': requests + 1, 'exit': code,
                              'shutdown_seconds': elapsed,
                              'stdout_bytes_after_exit': len(stdout or b''),
                              'stderr': stderr.decode()}))
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()


for trial in range(3):
    run(False, trial)
run(True, 3)
