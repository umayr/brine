#!/usr/bin/env python3
"""Serve one offline Procedure grant on a private operator-owned Unix socket."""
import argparse
import json
import os
from pathlib import Path
import re
import socket
import sqlite3
import stat
import sys
import threading
import time

from procedure_journal import journal, ReservationRefused
from procedure_runner import IMAGE, execute_reserved, source, ConfirmedFailure


def unique(pairs):
    obj = {}
    for key, value in pairs:
        if key in obj: raise ValueError('duplicate key')
        obj[key] = value
    return obj


def read_request(conn):
    data = bytearray(); deadline = time.monotonic() + 2
    while len(data) < 1024:
        remaining = deadline - time.monotonic()
        if remaining <= 0: raise ValueError('expired request')
        conn.settimeout(remaining)
        part = conn.recv(1024-len(data))
        if not part: break
        data.extend(part)
        if b'\n' in data: break
    if not data.endswith(b'\n') or data.count(b'\n') != 1: raise ValueError('invalid frame')
    return json.loads(data.decode('ascii'), object_pairs_hook=unique)


def handle(a, data, q):
    if type(q) is not dict: return 'rejected'
    op = q.get('op'); required = {'version','op','id','revision'}
    if op == 'run': required.add('expires')
    if (set(q) != required or type(q['version']) is not int or q['version'] != 1 or
        op not in ('run','status') or q['revision'] != a.sha256 or
        not isinstance(q['id'],str) or not re.fullmatch('[0-9a-f]{64}',q['id'])): return 'rejected'
    with journal(a.journal,readonly=op=='status') as db:
        row = db.execute('SELECT context,revision,image,state FROM runs WHERE id=?',(q['id'],)).fetchone()
        if row:
            if tuple(row)[:3] != (a.context,a.sha256,IMAGE): return 'rejected'
            return row['state']
        if op=='status': return 'absent'
        now = time.time()
        if type(q['expires']) is not int or not now < q['expires'] <= now+60: return 'rejected'
        try:
            execute_reserved(db,q['id'],a.context,a.sha256,data)
        except ConfirmedFailure: return 'failed'
        except ReservationRefused: return 'rejected'
        return 'succeeded'


def reply(conn, result):
    try: conn.sendall((json.dumps({'version':1,'state':result})+'\n').encode('ascii'))
    except OSError: pass  # a lost acknowledgement is not permission to rerun


def serve(listener, a, data):
    busy = threading.Lock()
    connections = threading.BoundedSemaphore(4)

    def process(conn):
        running = False
        try:
            with conn:
                try:
                    q = read_request(conn)
                except (ValueError, RecursionError, OSError):
                    reply(conn, 'rejected')
                    return
                if type(q) is dict and q.get('op') == 'run':
                    running = busy.acquire(blocking=False)
                    if not running:
                        reply(conn, 'rejected')
                        return
                try:
                    result = handle(a, data, q)
                except Exception:
                    result = 'unknown'  # never forward guest, SQL, CLI or caller details
                reply(conn, result)
        finally:
            if running:
                busy.release()
            connections.release()

    while True:
        conn, _ = listener.accept()
        if not connections.acquire(blocking=False):
            conn.close()
            continue
        try:
            threading.Thread(target=process, args=(conn,), daemon=False).start()
        except BaseException:
            connections.release()
            conn.close()
            raise


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for field in ('socket','context','sha256','journal','module'): p.add_argument('--'+field,required=True)
    a=p.parse_args()
    if not re.fullmatch('[A-Za-z0-9][A-Za-z0-9_.-]{0,127}',a.context) or a.context=='default': p.error('dedicated context required')
    if not re.fullmatch('[0-9a-f]{64}',a.sha256): p.error('invalid revision')
    path=Path(a.socket); parent=path.parent.lstat()
    if not path.is_absolute() or not stat.S_ISDIR(parent.st_mode) or parent.st_uid!=os.getuid() or stat.S_IMODE(parent.st_mode)!=0o700: p.error('absolute socket in a private owned directory required')
    data=source(a.module,a.sha256)
    with journal(a.journal): pass  # reconcile interrupted reservations before accepting clients
    os.umask(0o077)
    with socket.socket(socket.AF_UNIX,socket.SOCK_STREAM) as listener:
        listener.bind(str(path))  # never replace a pre-existing endpoint
        identity=path.lstat()
        try:
            listener.listen(4)
            serve(listener,a,data)
        finally:
            if path.exists() and os.path.samestat(path.lstat(),identity): path.unlink()

if __name__=='__main__':
    try: main()
    except (OSError,ValueError,sqlite3.Error,RuntimeError) as exc: sys.exit(str(exc))
