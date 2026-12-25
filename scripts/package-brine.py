#!/usr/bin/env python3
"""Put brine, dill and the pinned Pkl into one archive for each system.

make dist calls this with what it built. The same input makes the same bytes.
packaging/pkl holds Pkl's licence and notice texts, from the pinned version's
tag: take them again when the version changes.
"""
import gzip
from pathlib import Path
import subprocess
import sys
import tarfile

ROOT = Path(__file__).resolve().parent.parent
# Our name for a system, and Pkl's.
SYSTEMS = {
    'linux-amd64': 'linux-amd64', 'linux-arm64': 'linux-aarch64',
    'darwin-amd64': 'macos-amd64', 'darwin-arm64': 'macos-aarch64',
}


def entry(info):
    info.uid = info.gid = info.mtime = 0
    info.uname = info.gname = 'root'
    info.mode = 0o644 if info.name.endswith('.txt') else 0o755
    return info


def main():
    brine, dill, out = map(Path, sys.argv[1:4])
    out.mkdir(parents=True, exist_ok=True)
    for system, pkl_system in SYSTEMS.items():
        pkl = brine / system / 'pkl'
        subprocess.run([sys.executable, ROOT / 'dill/scripts/install-pkl.py', pkl, 'pkl-' + pkl_system], check=True)
        files = {'brine': brine / system / 'brine', 'dill': dill / f'dill-{system}', 'pkl': pkl}
        files.update({path.name: path for path in sorted((ROOT / 'packaging/pkl').glob('*.txt'))})
        archive = out / f'brine-{system}.tar.gz'
        with archive.open('wb') as raw, gzip.GzipFile('', 'wb', fileobj=raw, mtime=0) as packed, \
                tarfile.open(fileobj=packed, mode='w') as tar:
            for name, path in files.items():
                tar.add(path, arcname=name, filter=entry)
        print(archive)


if __name__ == '__main__':
    main()
