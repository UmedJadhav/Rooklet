#!/usr/bin/env python3
"""Verify a candidate with a public key obtained through an independent channel."""
import argparse
import hashlib
from pathlib import Path
import re
import subprocess

p = argparse.ArgumentParser(description=__doc__)
p.add_argument('candidate', type=Path)
p.add_argument('trusted_key', type=Path)
a = p.parse_args()
subprocess.run(['openssl', 'dgst', '-sha256', '-verify', str(a.trusted_key),
                '-signature', str(a.candidate/'SHA256SUMS.sig'), str(a.candidate/'SHA256SUMS')], check=True)
seen = set()
for line in (a.candidate/'SHA256SUMS').read_text().splitlines():
    digest, name = line.split('  ', 1)
    path = Path(name)
    if not re.fullmatch('[0-9a-f]{64}', digest) or path.is_absolute() or '..' in path.parts or name in seen:
        raise SystemExit('invalid checksum entry')
    seen.add(name)
    target = a.candidate / path
    if target.is_symlink() or not target.resolve().is_relative_to(a.candidate.resolve()):
        raise SystemExit('unsafe checksum path')
    if hashlib.sha256(target.read_bytes()).hexdigest() != digest:
        raise SystemExit('checksum mismatch: ' + name)
if not seen:
    raise SystemExit('empty manifest')
print('PASS signature and', len(seen), 'file checksums; signer trust supplied by caller')
