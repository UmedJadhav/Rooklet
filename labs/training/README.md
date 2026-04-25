# Phase 9 training lab

Use Python 3.12 (verified 3.12.14) and an isolated environment. Install exactly
requirements.txt; all direct/transitive versions were compatibility-resolved
before installation. NumPy implements array arithmetic; train.py implements the
optimizer itself. No Python is required on the inference server.

```sh
python3.12 -m venv /tmp/rooklet-training
/tmp/rooklet-training/bin/python -m pip install -r labs/training/requirements.txt
/tmp/rooklet-training/bin/python -m unittest discover -s labs/training -v
# Use a NEW empty directory; never replace the frozen checked-in evidence.
/tmp/rooklet-training/bin/python labs/training/train.py generate --out /tmp/sensor-run
/tmp/rooklet-training/bin/python labs/training/train.py freeze --out /tmp/sensor-run
/tmp/rooklet-training/bin/python labs/training/train.py evaluate --out /tmp/sensor-run
/tmp/rooklet-training/bin/python labs/training/train.py experiments --out /tmp/sensor-run
make fixture
go test -v ./internal/model ./internal/control
sh scripts/phase09-demo.sh
```

The final command requires the existing arm64 Podman VM, native cgroup control
and the pinned Go compiler. It extends the prior holistic real-command demo.
It uses explicitly authorized local identity/key mocks; creates no cloud assets;
and verifies removal of its own temporary VM processes, cgroups, state and keys.
The repeated benchmark is sequential local HTTPS, not a capacity/SLO benchmark.

freeze never opens test.json. evaluate takes an exclusive marker BEFORE opening
it and verifies all frozen hashes. To reproduce, use a fresh directory and compare
bytes, without changing candidates or claiming an independent test set. The
predeclared experiment and criteria live in models/sensor-v1/plan.json.

Primary references checked September 30, 2026:
- https://scikit-learn.org/stable/common_pitfalls.html (train-only preprocessing)
- https://scikit-learn.org/stable/modules/generated/sklearn.linear_model.LogisticRegression.html
  (installed 1.9.1, lbfgs, objective regularization compatibility)

No package cache or Python environment is committed. Dataset and model outputs
are small original synthetic artifacts; package licenses remain with the pinned
reference environment and are not embedded into the WASI guest.
