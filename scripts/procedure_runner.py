#!/usr/bin/env python3
"""Execute one operator-reviewed, content-addressed JavaScript module outside Brine."""
import argparse
import base64
import json
from procedure_input import inventory
import hashlib
import os
import re
import stat
import subprocess
import sys
import uuid
import sqlite3
from procedure_journal import journal, reserve, finish

IMAGE = 'node@sha256:c20202e30389495313c0525dea9595a486ff2b09dda6bdf40bf95706e2498a54'
LIMIT = 256 * 1024


def source(path, expected):
    # Read once: the bytes hashed below are the only bytes sent to the guest.
    fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW)
    with os.fdopen(fd, 'rb') as f:
        if not stat.S_ISREG(os.fstat(f.fileno()).st_mode):
            raise ValueError('procedure must be a regular file')
        data = f.read(LIMIT + 1)
    if not data or len(data) > LIMIT:
        raise ValueError('procedure must contain 1–262144 bytes')
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError('procedure revision mismatch')
    data.decode('utf-8')
    return data


class ConfirmedFailure(RuntimeError):
    """Guest exited unsuccessfully and its container was removed."""


def run(context, data, name, snapshot=None):
    docker = ['docker', '--context', context]
    # No caller-controlled image, runtime flags, mounts, env, command or network.
    # Never inherit image entrypoint behavior; modules arrive solely via stdin.
    args = ['create', '--pull=never', '--name', name, '--network=none',
            '--read-only', '--user=65534:65534', '--cap-drop=ALL',
            '--security-opt=no-new-privileges', '--memory=128m', '--memory-swap=128m',
            '--cpus=0.5', '--pids-limit=32', '--ulimit=nofile=64:64',
            '--shm-size=1m', '--log-driver=none', '-i', '--entrypoint=/usr/local/bin/node',
            IMAGE, '--max-old-space-size=48', '--input-type=module', '-']
    if snapshot is not None:
        # Keep reviewed bytes separate from input; never interpolate names into code.
        args[-1:] = ['-e', "let b='';process.stdin.setEncoding('utf8');for await(const c of process.stdin)b+=c;const {module,input}=JSON.parse(b);globalThis.brineProcedureInput=Object.freeze(input);await import('data:text/javascript;base64,'+module)"]
        data=json.dumps({'module':base64.b64encode(data).decode('ascii'),'input':snapshot}).encode('ascii')
    # Docker diagnostics on create are trusted; do not relay any guest output.
    try:
        cid = subprocess.check_output(docker + args, timeout=20).decode('ascii').strip()
    except (subprocess.SubprocessError, UnicodeError):
        raise RuntimeError(f'create unconfirmed; inspect {name} on the selected context') from None
    if not re.fullmatch('[0-9a-f]{64}', cid):
        raise RuntimeError(f'unconfirmed container ID; inspect {name}')
    try:
        status = subprocess.run(docker + ['start', '-ai', cid], input=data,
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                timeout=15).returncode
        observed = subprocess.check_output(docker + ['inspect', '--format',
            '{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}', cid], timeout=5)
        if re.fullmatch(rb'exited [1-9][0-9]* (?:true|false)', observed.strip()):
            raise ConfirmedFailure('procedure exited unsuccessfully')
        if status or observed.strip() != b'exited 0 false':
            raise RuntimeError('procedure did not complete successfully')
    finally:
        try:
            subprocess.run(docker + ['rm', '-f', cid], check=True, timeout=10,
                           stdout=subprocess.DEVNULL)
        except (OSError, subprocess.SubprocessError):
            raise RuntimeError(f'cleanup unconfirmed; inspect container {cid} on {context}') from None


def execute_reserved(db, run_id, context, revision, data, snapshot=None, *, reserve_run=reserve):
    name = 'brine-procedure-' + uuid.uuid4().hex
    reserve_run(db, run_id, context, revision, IMAGE, name)
    try:
        run(context, data, name, snapshot)
    except ConfirmedFailure:
        finish(db, run_id, 'failed')
        raise
    except BaseException:
        finish(db, run_id, 'unknown')
        raise
    finish(db, run_id, 'succeeded')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--context', required=True, help='explicit dedicated Docker context')
    parser.add_argument('--sha256', required=True, help='previously reviewed revision')
    parser.add_argument('--journal', help='initialized private local journal directory')
    parser.add_argument('--run-id', help='unique non-secret invocation/slot ID; prevents replay in this journal')
    parser.add_argument('--inventory-port', type=int)
    parser.add_argument('--inventory-key-file')
    parser.add_argument('--inventory-stack')
    parser.add_argument('module')
    args = parser.parse_args()
    if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,127}', args.context) or args.context == 'default':
        parser.error('explicit non-default context required')
    if not re.fullmatch('[0-9a-f]{64}', args.sha256):
        parser.error('expected lowercase SHA-256 digest')
    if (args.journal is None) != (args.run_id is None):
        parser.error('--journal and --run-id must be supplied together')
    try:
        data = source(args.module, args.sha256)
        grant=(args.inventory_port,args.inventory_key_file,args.inventory_stack)
        if any(v is not None for v in grant) and (None in grant or args.journal is None):
            parser.error('inventory requires port, private key file, stack and journal')
        snapshot=inventory(*grant) if args.inventory_port is not None else None
        if args.journal is None:
            run(args.context, data, 'brine-procedure-' + uuid.uuid4().hex)
        else:
            with journal(args.journal) as db:
                execute_reserved(db, args.run_id, args.context, args.sha256, data, snapshot)
    except (OSError, ValueError, RuntimeError, sqlite3.Error, subprocess.SubprocessError) as exc:
        print(f'procedure failed: {exc}', file=sys.stderr)
        return 1
    print(f'completed offline procedure sha256:{args.sha256}')
    return 0


if __name__ == '__main__':
    sys.exit(main())
