#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: $0 <VERSION> <DIST_DIR>" >&2
  exit 1
}

if [[ $# -ne 2 ]]; then
  usage
fi

VERSION="$1"
DIST_DIR="$2"

if [[ -z "$VERSION" ]]; then
  echo "error: VERSION must be non-empty (e.g. v0.1)" >&2
  exit 1
fi

if [[ -z "$DIST_DIR" ]]; then
  echo "error: DIST_DIR must be non-empty" >&2
  exit 1
fi

ROOT="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

export GOTOOLCHAIN=local

make toolchain
go mod verify
(cd labs/wasm-inspect && go mod verify)

mkdir -p "$DIST_DIR"
DIST_ABS="$(CDPATH='' cd -- "$DIST_DIR" && pwd)"

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/rooklet-package-release.XXXXXX")"
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

COMMIT="$(git rev-parse HEAD)"
GO_VERSION="$(go env GOVERSION)"

TARGETS=(
  "linux/amd64"
  "linux/arm64"
  "darwin/arm64"
  "darwin/amd64"
)

BINARIES=(
  "./cmd/rooklet"
  "./cmd/walkthrough"
  "./cmd/controlplane"
  "./cmd/blobstore"
  "./cmd/identityadmin"
  "./cmd/gateway"
  "./cmd/worker"
  "./cmd/executor"
  "./cmd/validator"
  "./cmd/snapshotproxy"
)

WASM_FIXTURES=(
  "hello"
  "engine"
  "function"
  "performance"
  "model"
)

create_deterministic_targz() {
  local stage_root="$1"
  local entry_name="$2"
  local out_archive="$3"
  python3 - "$stage_root" "$entry_name" "$out_archive" <<'PY'
import gzip
import os
import pathlib
import sys
import tarfile

stage_root = pathlib.Path(sys.argv[1])
entry_name = sys.argv[2]
out_archive = pathlib.Path(sys.argv[3])
base = stage_root / entry_name

def add_entry(tf: tarfile.TarFile, path: pathlib.Path) -> None:
    rel = path.relative_to(stage_root).as_posix()
    st = path.lstat()
    ti = tarfile.TarInfo(name=rel)
    ti.uid = 0
    ti.gid = 0
    ti.uname = ""
    ti.gname = ""
    ti.mtime = 0
    if path.is_dir():
        ti.type = tarfile.DIRTYPE
        ti.mode = 0o755
        ti.size = 0
        tf.addfile(ti)
        for child in sorted(path.iterdir(), key=lambda p: p.name):
            if child.name == ".DS_Store":
                continue
            add_entry(tf, child)
    elif path.is_symlink():
        ti.type = tarfile.SYMTYPE
        ti.linkname = os.readlink(path)
        ti.mode = 0o777
        tf.addfile(ti)
    else:
        ti.type = tarfile.REGTYPE
        ti.mode = 0o755 if (st.st_mode & 0o111) else 0o644
        ti.size = st.st_size
        with path.open("rb") as fh:
            tf.addfile(ti, fh)

with out_archive.open("wb") as raw_fh:
    with gzip.GzipFile(filename="", mode="wb", fileobj=raw_fh, mtime=0) as gz_fh:
        with tarfile.open(fileobj=gz_fh, mode="w", format=tarfile.PAX_FORMAT) as tf:
            add_entry(tf, base)
PY
}

echo "Building Wasm guest fixtures with two-pass reproducibility check..."
FIXTURES_OUT="$WORK_DIR/wasm-fixtures"
mkdir -p "$FIXTURES_OUT"
for fixture in "${WASM_FIXTURES[@]}"; do
  for pass in first second; do
    mkdir -p "$WORK_DIR/wasm-$pass"
    GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build \
      -trimpath -buildvcs=false \
      -o "$WORK_DIR/wasm-$pass/$fixture.wasm" \
      "./labs/fixtures/$fixture"
  done
  cmp "$WORK_DIR/wasm-first/$fixture.wasm" "$WORK_DIR/wasm-second/$fixture.wasm"
  cp "$WORK_DIR/wasm-first/$fixture.wasm" "$FIXTURES_OUT/$fixture.wasm"
done

copy_fixtures_into() {
  local dest_fixtures="$1"
  mkdir -p "$dest_fixtures/models/sensor-v1"
  for fixture in "${WASM_FIXTURES[@]}"; do
    cp "$FIXTURES_OUT/$fixture.wasm" "$dest_fixtures/$fixture.wasm"
  done
  cp models/sensor-v1/bundle.json "$dest_fixtures/models/sensor-v1/bundle.json"
  cp models/sensor-v1/MODEL_CARD.md "$dest_fixtures/models/sensor-v1/MODEL_CARD.md"
}

WASM_STAGE_NAME="rooklet-${VERSION}-wasm-fixtures"
WASM_STAGE_DIR="$WORK_DIR/stage/$WASM_STAGE_NAME"
mkdir -p "$WASM_STAGE_DIR/abi"
copy_fixtures_into "$WASM_STAGE_DIR/fixtures"
cp LICENSE "$WASM_STAGE_DIR/LICENSE"
cp abi/v1.md "$WASM_STAGE_DIR/abi/v1.md"
cat > "$WASM_STAGE_DIR/BUILD_MANIFEST.txt" <<EOF
version=${VERSION}
commit=${COMMIT}
go_version=${GO_VERSION}
target=wasip1/wasm
build_flags=CGO_ENABLED=0 -trimpath -buildvcs=false
reproducibility=verified-two-pass-byte-identical
EOF
create_deterministic_targz "$WORK_DIR/stage" "$WASM_STAGE_NAME" "$DIST_ABS/${WASM_STAGE_NAME}.tar.gz"

for target in "${TARGETS[@]}"; do
  os="${target%/*}"
  arch="${target#*/}"
  echo "Building ${os}/${arch} binaries with two-pass reproducibility check..."

  for pass in first second; do
    mkdir -p "$WORK_DIR/bin-${pass}/${os}-${arch}"
    GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build \
      -trimpath -buildvcs=false \
      -o "$WORK_DIR/bin-${pass}/${os}-${arch}/" \
      "${BINARIES[@]}"
  done

  BUNDLE_NAME="rooklet-${VERSION}-${os}-${arch}"
  BUNDLE_DIR="$WORK_DIR/stage/${BUNDLE_NAME}"
  mkdir -p "$BUNDLE_DIR/bin" "$BUNDLE_DIR/infra" "$BUNDLE_DIR/abi"

  for binary in "$WORK_DIR/bin-first/${os}-${arch}/"*; do
    name="$(basename "$binary")"
    cmp "$binary" "$WORK_DIR/bin-second/${os}-${arch}/${name}"
    cp "$binary" "$BUNDLE_DIR/bin/${name}"
  done

  copy_fixtures_into "$BUNDLE_DIR/fixtures"
  cp -R infra/local "$BUNDLE_DIR/infra/local"
  cp -R infra/regions "$BUNDLE_DIR/infra/regions"
  cp LICENSE README.md architecture.md "$BUNDLE_DIR/"
  cp abi/v1.md "$BUNDLE_DIR/abi/v1.md"

  cat > "$BUNDLE_DIR/BUILD_MANIFEST.txt" <<EOF
version=${VERSION}
commit=${COMMIT}
go_version=${GO_VERSION}
target=${os}/${arch}
build_flags=CGO_ENABLED=0 -trimpath -buildvcs=false
reproducibility=verified-two-pass-byte-identical
EOF

  create_deterministic_targz "$WORK_DIR/stage" "$BUNDLE_NAME" "$DIST_ABS/${BUNDLE_NAME}.tar.gz"
done

python3 - "$DIST_ABS" <<'PY'
import hashlib
import pathlib
import sys

dist = pathlib.Path(sys.argv[1])
archives = sorted(p for p in dist.iterdir() if p.is_file() and p.name.endswith(".tar.gz"))
rows = []
for archive in archives:
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    rows.append(f"{digest}  {archive.name}")
(dist / "SHA256SUMS").write_text("\n".join(rows) + "\n", encoding="utf-8")
PY

echo "Packaged release ${VERSION} into ${DIST_ABS}:"
cat "$DIST_ABS/SHA256SUMS"
