#!/usr/bin/env python3
"""Exercise the actual generated cleanup shell without VM side effects."""
import ast,pathlib,subprocess,tempfile
source=pathlib.Path(__file__).with_name('phase08-benchmark.py').read_text()
tree=ast.parse(source)
node=next(n.value for n in ast.walk(tree) if isinstance(n,ast.Assign) and any(isinstance(t,ast.Name) and t.id=='cleanup' for t in n.targets))
with tempfile.TemporaryDirectory(prefix='rooklet-phase08-cleanup-test-') as base:
 remote=pathlib.Path(base)/'state';group=pathlib.Path(base)/'group'
 remote.mkdir();group.mkdir();(remote/'token').write_text('test-only');(remote/'server.pid').write_text('999999');(group/'cgroup.events').write_text('populated 0\n')
 program=eval(compile(ast.Expression(node),'<cleanup>','eval'),{'remote':str(remote),'group':str(group),'runtime_scope':str(pathlib.Path(base)/'runtime.lock')})
 program='kill() { echo UNSCOPED_KILL; return 1; }\nrmdir() { return 1; }\n'+program
 result=subprocess.run(['sh','-c',program],capture_output=True,text=True)
 assert result.returncode!=0,'cleanup failure hidden'
 assert 'UNSCOPED_KILL' not in result.stdout,'signalled a PID outside the dedicated service cgroup'
 assert not remote.exists(),'credential state retained'
 assert 'PASS dedicated' not in result.stdout and 'FAIL dedicated' in result.stdout
 print('PASS Phase 8 cleanup failure remains a failure and still removes sensitive state')
