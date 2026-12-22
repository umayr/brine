#!/usr/bin/env python3
"""Synthetic socket-level concurrency test; no Docker or live target required."""
import importlib.util
import json
import socket
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from procedure_journal import journal

spec = importlib.util.spec_from_file_location('listener', Path(__file__).with_name('serve-offline-procedure.py'))
listener_module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(listener_module)


class ListenerTest(unittest.TestCase):
    def test_status_and_busy_run(self):
        with tempfile.TemporaryDirectory() as directory:
            with journal(directory, init=True): pass
            path = str(Path(directory) / 'socket')
            server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            server.bind(path)
            server.listen(4)
            args = SimpleNamespace(journal=directory, context='synthetic', sha256='a'*64)
            entered, release, stopping = threading.Event(), threading.Event(), threading.Event()
            admitted, release_admitted = threading.Event(), threading.Event()
            hold_slow, reading_slow, release_slow = threading.Event(), threading.Event(), threading.Event()
            hold_late, reading_late, release_late = threading.Event(), threading.Event(), threading.Event()
            original_read = listener_module.read_request
            calls, listener_errors = [], []

            def read_request(conn):
                if hold_slow.is_set():
                    hold_slow.clear()
                    reading_slow.set()
                    if not release_slow.wait(5):
                        raise ValueError('synthetic read timed out')
                if hold_late.is_set():
                    reading_late.set()
                    if not release_late.wait(5):
                        raise ValueError('synthetic late read timed out')
                return original_read(conn)

            original_execute = listener_module.execute_reserved

            def held_execute(*args, **kwargs):
                # Admitted, but not yet reserved in the journal.
                admitted.set()
                if not release_admitted.wait(5):
                    raise RuntimeError('test admission timed out')
                return original_execute(*args, **kwargs)

            def fake_run(context, data, name):
                calls.append(name)
                entered.set()
                if not release.wait(5): raise RuntimeError('test timed out')

            def request(op, run_id):
                s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                s.settimeout(3)
                s.connect(path)
                q = dict(version=1, op=op, id=run_id, revision=args.sha256)
                if op == 'run': q['expires'] = int(time.time()) + 30
                s.sendall((json.dumps(q)+'\n').encode())
                return s

            def response(s):
                with s, s.makefile('rb') as stream:
                    return json.loads(stream.readline())['state']

            def accept():
                conn, address = server.accept()
                if stopping.is_set():
                    conn.close()
                    raise OSError('fixture stopped')
                return conn, address

            def serve():
                try:
                    listener_module.serve(SimpleNamespace(accept=accept), args, b'synthetic')
                except OSError as exc:
                    if not stopping.is_set():
                        listener_errors.append(exc)

            with patch('procedure_runner.run', fake_run), patch.object(listener_module, 'read_request', read_request), \
                    patch.object(listener_module, 'execute_reserved', held_execute):
                thread = threading.Thread(target=serve, daemon=True)
                thread.start()

                def stop_listener():
                    if not stopping.is_set():
                        stopping.set()
                        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as wake:
                            wake.connect(path)
                    thread.join(3)
                    self.assertFalse(thread.is_alive())

                try:
                    with request('run', 'b'*64) as first:
                        try:
                            self.assertTrue(admitted.wait(3))
                            self.assertEqual(response(request('status','b'*64)), 'unknown')
                            self.assertEqual(response(request('status','c'*64)), 'absent')
                            release_admitted.set()
                            self.assertTrue(entered.wait(3))
                            hold_slow.set()
                            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as slow:
                                slow.connect(path)
                                slow.sendall(b'{')
                                self.assertTrue(reading_slow.wait(3))
                                self.assertEqual(response(request('status','b'*64)), 'running')
                                slow.shutdown(socket.SHUT_WR)
                                release_slow.set()
                                self.assertEqual(response(slow), 'rejected')
                            self.assertEqual(response(request('run','c'*64)), 'rejected')
                            self.assertEqual(response(request('status','c'*64)), 'absent')
                        finally:
                            release_admitted.set()
                            release_slow.set()
                            release.set()
                        self.assertEqual(response(first), 'succeeded')
                    self.assertEqual(len(calls), 1)
                    self.assertEqual(response(request('status','b'*64)), 'succeeded')
                    hold_late.set()
                    with request('run', 'd'*64) as late:
                        self.assertTrue(reading_late.wait(3))
                        stop_listener()
                        release_late.set()
                        self.assertEqual(response(late), 'rejected')
                    with journal(directory, readonly=True) as db:
                        self.assertIsNone(db.execute('SELECT 1 FROM runs WHERE id=?', ('d'*64,)).fetchone())
                    self.assertEqual(len(calls), 1)
                finally:
                    release_late.set()
                    stop_listener()
                    server.close()
                self.assertEqual(listener_errors, [])


if __name__ == '__main__':
    unittest.main()
