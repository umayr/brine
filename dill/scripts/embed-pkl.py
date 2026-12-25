#!/usr/bin/env python3
"""Put the pinned Pkl of each released system where the embedpkl build takes it.

make dist runs this first. Each is checked against pkl-toolchain.json.
"""
import gzip
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
# Go's name for a system, and Pkl's.
SYSTEMS = {
    'linux-amd64': 'linux-amd64', 'linux-arm64': 'linux-aarch64',
    'darwin-amd64': 'macos-amd64', 'darwin-arm64': 'macos-aarch64',
}

for system, pkl_system in SYSTEMS.items():
    packed = ROOT / f'internal/loader/pkl-{system}.gz'
    pkl = packed.with_suffix('.tmp')
    subprocess.run([sys.executable, ROOT / 'scripts/install-pkl.py', pkl, 'pkl-' + pkl_system], check=True)
    # No time or name in it, so that the same Pkl makes the same program.
    packed.write_bytes(gzip.compress(pkl.read_bytes(), 9, mtime=0))
    pkl.unlink()
    print(f'{packed.name}: {packed.stat().st_size} bytes')
