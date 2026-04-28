"""Add visible stage counters only to an archived Raptor baseline copy."""
from pathlib import Path
import sys

root = Path(sys.argv[1])
changes = {
    "internal/runtime/runtime.go": [
        ("mod, err := r.runtime.CompileModule", 'fmt.Println("TRACE stage=compile")\n\tmod, err := r.runtime.CompileModule'),
        ("_, err := r.runtime.InstantiateModule", 'fmt.Println("TRACE stage=instantiate-and-execute")\n\t_, err := r.runtime.InstantiateModule'),
    ],
    "internal/actrs/runtime.go": [
        ("deploy, err := r.store.GetDeployment", 'fmt.Println("TRACE stage=artifact-load")\n\tdeploy, err := r.store.GetDeployment'),
    ],
    "internal/actrs/runtime_manager.go": [
        ("import (", 'import (\n "fmt"'),
        ("if pid == nil {", 'if pid == nil {\n fmt.Println("TRACE stage=actor-activate")'),
    ],
}
for name, replacements in changes.items():
    path = root / name
    source = path.read_text()
    for old, new in replacements:
        if source.count(old) != 1:
            raise SystemExit(f"unexpected baseline text in {name}: {old}")
        source = source.replace(old, new)
    path.write_text(source)
