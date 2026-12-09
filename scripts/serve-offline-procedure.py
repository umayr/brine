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

from procedure_journal import journal, reserve, ReservationRefused
from procedure_input import inventory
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


def handle(a, data, q, *, reserve_run=reserve):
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
        snapshot = None
        if a.inventory_port is not None:
            # An acquisition failure precedes reservation; unlike a lost guest
            # result this is a confirmed refusal. Do not cache earlier input.
            try: snapshot = inventory(a.inventory_port,a.inventory_key_file,a.inventory_stack)
            except (OSError,ValueError): return 'rejected'
            if time.time() >= q['expires']: return 'rejected'
        try:
            execute_reserved(db,q['id'],a.context,a.sha256,data,snapshot,reserve_run=reserve_run)
        except ConfirmedFailure: return 'failed'
        except ReservationRefused: return 'rejected'
        return 'succeeded'


def reply(conn, result):
    try: conn.sendall((json.dumps({'version':1,'state':result})+'\n').encode('ascii'))
    except OSError: pass  # a lost acknowledgement is not permission to rerun


def serve(listener, a, data):
    busy = threading.Lock()
    connections = threading.BoundedSemaphore(4)
    admission = threading.Lock()
    closing = False
    active_id = None

    def reserve_while_open(*args):
        # Serialize withdrawal and the durable reservation, not guest work.
        with admission:
            if closing:
                raise ReservationRefused('listener is stopping')
            reserve(*args)

    def process(conn):
        nonlocal active_id
        running = False
        try:
            with conn:
                try:
                    q = read_request(conn)
                except (ValueError, RecursionError, OSError):
                    reply(conn, 'rejected')
                    return
                op = q.get('op') if type(q) is dict else None
                if op == 'run':
                    with admission:
                        running = not closing and busy.acquire(blocking=False)
                        if running:
                            active_id = q.get('id')
                    if not running:
                        reply(conn, 'rejected')
                        return
                try:
                    if op == 'status':
                        # Don't let a receipt query race reservation or clearing
                        # the in-flight identity during pre-reservation input.
                        with admission:
                            result = handle(a, data, q)
                            if result == 'absent' and active_id == q.get('id'):
                                result = 'unknown'
                    else:
                        result = handle(a, data, q, reserve_run=reserve_while_open)
                except Exception:
                    result = 'unknown'  # never forward guest, SQL, CLI or caller details
                reply(conn, result)
        finally:
            if running:
                with admission:
                    active_id = None
                    busy.release()
            connections.release()

    try:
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
    finally:
        with admission:
            closing = True


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for field in ('socket','context','sha256','journal','module'): p.add_argument('--'+field,required=True)
    p.add_argument('--inventory-port',type=int)
    p.add_argument('--inventory-key-file')
    p.add_argument('--inventory-stack')
    a=p.parse_args()
    grant=(a.inventory_port,a.inventory_key_file,a.inventory_stack)
    if any(x is not None for x in grant) and (None in grant or not 1 <= a.inventory_port <= 65535 or not Path(a.inventory_key_file).is_absolute() or not re.fullmatch('[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}',a.inventory_stack)):
        p.error('inventory requires a loopback port, absolute private key file and stack')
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
