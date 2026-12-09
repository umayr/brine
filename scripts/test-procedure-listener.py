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
            args = SimpleNamespace(journal=directory, context='synthetic', sha256='a'*64, inventory_port=None)
            entered, release, stopping = threading.Event(), threading.Event(), threading.Event()
            calls, listener_errors = [], []

            def fake_run(context, data, name, snapshot=None):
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

            with patch('procedure_runner.run', fake_run):
                thread = threading.Thread(target=serve, daemon=True)
                thread.start()
                try:
                    with request('run', 'b'*64) as first:
                        try:
                            self.assertTrue(entered.wait(3))
                            self.assertEqual(response(request('status','b'*64)), 'running')
                            self.assertEqual(response(request('run','c'*64)), 'rejected')
                            self.assertEqual(response(request('status','c'*64)), 'absent')
                        finally:
                            release.set()
                        self.assertEqual(response(first), 'succeeded')
                    self.assertEqual(len(calls), 1)
                    self.assertEqual(response(request('status','b'*64)), 'succeeded')
                finally:
                    stopping.set()
                    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as wake:
                        wake.connect(path)
                    thread.join(3)
                    server.close()
                self.assertFalse(thread.is_alive())
                self.assertEqual(listener_errors, [])


if __name__ == '__main__':
    unittest.main()
