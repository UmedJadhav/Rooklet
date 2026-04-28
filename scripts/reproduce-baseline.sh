#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -ne 1 ]; then
  echo "usage: $0 /path/to/raptor" >&2
  exit 2
fi
repo=$(cd "$1" && pwd)
script_dir=$(cd "$(dirname "$0")" && pwd)
revision=83967504867b35e341869e1051d750f6b7618d1d
copy_dir=$(mktemp -d "${TMPDIR:-/tmp}/rooklet-baseline.XXXXXX")
echo "Preserved baseline copy/logs: $copy_dir"
git -C "$repo" archive "$revision" | tar -x -C "$copy_dir"
cd "$copy_dir"
export GOTOOLCHAIN=local
go version | tee toolchain.log
# Missing fixture is an expected observed failure, not a successful test.
if go test -count=1 ./... > without-fixture.log 2>&1; then
  echo "Unexpected success before fixture build; inspect without-fixture.log" >&2
  exit 1
fi
if ! grep -q 'TestRuntimeInvokeGoCode' without-fixture.log || ! grep -q 'helloworld.wasm' without-fixture.log; then
  cat without-fixture.log
  echo "Failure did not establish the expected missing-fixture condition" >&2
  exit 1
fi
make test 2>&1 | tee make-test.log
go test -count=1 ./... 2>&1 | tee full-test.log
cp "$script_dir/../docs/experiments/phase00_trace_test.go.txt" internal/actrs/phase00_trace_test.go
python3 "$script_dir/instrument-baseline.py" "$copy_dir"
gofmt -w internal/actrs/phase00_trace_test.go
go test -count=1 -run TestPhase00Trace -v -timeout 30s ./internal/actrs 2>&1 | tee trace.log
# Counts assert the prediction; timing values are illustrative, not benchmarks.
test "$(grep -c 'TRACE stage=actor-activate' trace.log)" -eq 1
test "$(grep -c 'TRACE stage=artifact-load' trace.log)" -eq 1
test "$(grep -c 'TRACE stage=compile' trace.log)" -eq 1
test "$(grep -c 'TRACE stage=instantiate-and-execute' trace.log)" -eq 2
echo "Baseline and trace passed; logs preserved in $copy_dir"
