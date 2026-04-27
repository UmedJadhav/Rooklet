#!/bin/sh
# Local candidate only; no registry upload, tag, or production approval.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
export GOTOOLCHAIN=local
OUT=${1:?usage: release-poc.sh NEW_OUTPUT_DIR PRIVATE_SIGNING_KEY}
SIGNING_KEY=${2:?existing private RSA signing key required}
test ! -e "$OUT"
test -f "$SIGNING_KEY"
make toolchain
# Pin the actual SBOM generator as well as Go/module inputs.
test "$(syft version -o json | python3 -c 'import json,sys; print(json.load(sys.stdin)["version"])')" = '1.52.0'
go mod verify
# Rebuild the exact committed console from pinned dependencies.
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
pnpm --dir web audit --audit-level=high > /dev/null
mkdir -p "$OUT/bin" "$OUT/fixtures" "$OUT/notices"
OUT=$(cd "$OUT" && pwd)
TMP=$(mktemp -d /tmp/rooklet-release.XXXXXX)
trap 'rm -rf "$TMP"' EXIT
for arch in arm64 amd64; do
 for pass in first second; do
  mkdir -p "$TMP/$pass/$arch"
  GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$TMP/$pass/$arch/" ./cmd/controlplane ./cmd/blobstore ./cmd/identityadmin ./cmd/executor ./cmd/validator ./cmd/rooklet ./cmd/gateway ./cmd/worker ./cmd/walkthrough
 done
 for binary in "$TMP/first/$arch/"*; do
  name=$(basename "$binary")
  cmp "$binary" "$TMP/second/$arch/$name"
  cp "$binary" "$OUT/bin/$name-linux-$arch"
 done
done
for fixture in function model; do
 for pass in first second; do
  GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$TMP/$pass/$fixture.wasm" "./labs/fixtures/$fixture"
 done
 cmp "$TMP/first/$fixture.wasm" "$TMP/second/$fixture.wasm"
 cp "$TMP/first/$fixture.wasm" "$OUT/fixtures/"
done
mkdir -p "$OUT/frontend"
cp web/package.json web/pnpm-lock.yaml "$OUT/frontend/"
cp -R internal/control/console "$OUT/frontend/assets"
pnpm --dir web audit --json > "$OUT/frontend/dependency-audit.json"
pnpm --dir web licenses list --json > "$OUT/frontend/licenses.json"
python3 - "$OUT" <<'PY_FRONTEND'
import pathlib, shutil, sys
out=pathlib.Path(sys.argv[1])/'notices'/'frontend'; out.mkdir()
for scope in pathlib.Path('web/node_modules/.pnpm').glob('*/node_modules'):
    for p in scope.glob('**/LICENSE*'):
        if p.is_file() and not p.is_symlink():
            target=out/(scope.parent.name+'-'+p.parent.name+'-'+p.name)
            shutil.copyfile(p,target)
PY_FRONTEND
cp models/sensor-v1/bundle.json "$OUT/fixtures/"
cp LICENSE NOTICE "$OUT/"
cp -R infra/local "$OUT/local"
cp docs/runbooks/phase13-local.md "$OUT/LOCAL-SETUP.md"
# Capture exact build inputs, including deliberate uncommitted candidate edits.
# Evidence logs are linked from the repository, not copied while being written.
python3 - "$OUT" <<'PY_SOURCE'
import io, pathlib, subprocess, sys, tarfile
paths = subprocess.check_output(['git','ls-files','--cached','--others','--exclude-standard','-z']).decode().split('\0')
with tarfile.open(pathlib.Path(sys.argv[1])/'source.tar', 'w') as archive:
    for name in sorted(set(paths)):
        if not name or name.startswith('docs/evidence/') or not pathlib.Path(name).is_file(): continue
        data = pathlib.Path(name).read_bytes()
        info = tarfile.TarInfo(name); info.size = len(data); info.mode = pathlib.Path(name).stat().st_mode & 0o777
        archive.addfile(info, io.BytesIO(data))
PY_SOURCE
cp -R licenses/. "$OUT/notices/"
go list -m -json all > "$OUT/modules.json"
# Collect module-root license/notice files for all resolved transitive modules.
# Inventory is evidence; human redistribution review remains required.
python3 - "$OUT" <<'PY'
import json, pathlib, shutil, sys
out = pathlib.Path(sys.argv[1]); text = (out/'modules.json').read_text(); decoder = json.JSONDecoder()
modules = []; missing = []
while text.strip():
    obj, end = decoder.raw_decode(text.lstrip()); text = text.lstrip()[end:]; modules.append(obj)
for obj in modules:
    if obj.get('Main'): continue
    root = pathlib.Path(obj['Dir']); dest = out/'notices'/(obj['Path'].replace('/','_')+'@'+obj['Version'])
    files = [p for p in root.iterdir() if p.is_file() and p.name.lower().startswith(('license','copying','notice','copyright'))]
    if not files: missing.append(obj['Path'])
    dest.mkdir()
    for p in files: shutil.copyfile(p, dest/p.name)
# Strip host cache paths from the distributed inventory.
(out/'modules.json').write_text(json.dumps([{k:v for k,v in obj.items() if k not in ('Dir','GoMod')} for obj in modules], indent=2)+'\n')
(out/'notice-review.json').write_text(json.dumps({'missing_root_notices': missing, 'human_review': 'pending'}, indent=2)+'\n')
PY
{
 echo 'kind=local-poc-candidate (not a production release)'
 git rev-parse HEAD
 git status --short --untracked-files=all
 go version
 echo 'build_flags=-trimpath -buildvcs=false CGO_ENABLED=0'
 echo 'reproducibility=two builds compared byte-for-byte for both Linux architectures and guest fixtures'
 echo 'model_source=models/sensor-v1; see model card and Phase09 evidence'
} > "$OUT/provenance.txt"
syft scan "dir:$OUT" -o "spdx-json=$OUT/sbom.spdx.json" --quiet
# Fresh advisory lookup, pinned scanner. Failure leaves an unsigned candidate.
go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 ./... > "$OUT/vulnerability-scan.txt" 2>&1
python3 - "$OUT" <<'PY'
import hashlib, pathlib, sys
out=pathlib.Path(sys.argv[1]); rows=[]
for p in sorted(out.rglob('*')):
    if p.is_file(): rows.append(hashlib.sha256(p.read_bytes()).hexdigest()+'  '+p.relative_to(out).as_posix())
(out/'SHA256SUMS').write_text('\n'.join(rows)+'\n')
PY
openssl pkey -in "$SIGNING_KEY" -pubout -out "$OUT/signing-public.pem"
openssl dgst -sha256 -sign "$SIGNING_KEY" -out "$OUT/SHA256SUMS.sig" "$OUT/SHA256SUMS"
openssl dgst -sha256 -verify "$OUT/signing-public.pem" -signature "$OUT/SHA256SUMS.sig" "$OUT/SHA256SUMS"
echo "PASS candidate built, scanned, SBOM inventoried and signed at $OUT"
echo 'Public-key trust must be established independently; this does not authorize publication.'
