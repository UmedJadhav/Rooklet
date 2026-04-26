#!/usr/bin/env python3
"""Fault-inject shell cleanup failure without touching a real VM or cgroup."""
from pathlib import Path
import subprocess
import tempfile

source = Path(__file__).with_name('phase06-mock-demo.sh').read_text()
functions = source[source.index('cleanup() {'):source.index('trap on_exit EXIT')]
with tempfile.TemporaryDirectory(prefix='rooklet-cleanup-test-') as base:
    root, group = Path(base)/'state', Path(base)/'group'
    root.mkdir(); group.mkdir()
    (root/'mock-key').write_text('test-only')
    (group/'cgroup.events').write_text('populated 0\n')
    program = 'set -e\nROOT=$1\nCGROUP=$2\n' + functions + '\nrmdir() { return 1; }\ntrap on_exit EXIT\nexit 7\n'
    result = subprocess.run(['sh', '-c', program, 'test', str(root), str(group)], capture_output=True, text=True)
    assert result.returncode == 7, 'original failure overwritten'
    assert not root.exists(), 'sensitive state retained after cgroup cleanup failure'
    assert 'FAIL cleanup' in result.stderr and 'PASS cleanup' not in result.stdout
    print('PASS cleanup failure preserves original exit and still removes sensitive state')
