"""Opt-in isolated engine qualification; never selects a default Docker context."""
import hashlib
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from procedure_runner import run

RUN = Path(__file__).with_name('run-offline-procedure.py')
CTX = os.environ.get('BRINE_PROCEDURE_TEST_CONTEXT')


class OfflineProcedureCleanup(unittest.TestCase):
    def test_cleanup_launch_failure_keeps_container_identity(self):
        cid = 'a' * 64
        with patch.object(subprocess, 'check_output', side_effect=[cid.encode(), b'exited 0 false']), \
                patch.object(subprocess, 'run', side_effect=[subprocess.CompletedProcess([], 0), OSError('cannot launch')]) as docker:
            with self.assertRaisesRegex(RuntimeError, f'cleanup unconfirmed; inspect container {cid} on fixture-docker'):
                run('fixture-docker', b'process.exit(0)', 'brine-procedure-fixture')
            self.assertEqual(docker.call_args.args[0], ['docker', '--context', 'fixture-docker', 'rm', '-f', cid])


@unittest.skipUnless(CTX, 'set BRINE_PROCEDURE_TEST_CONTEXT to a dedicated Docker context')
class OfflineProcedure(unittest.TestCase):
    def invoke(self, body, *, digest=None):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'procedure.mjs'
            path.write_bytes(body)
            args = [sys.executable, str(RUN), '--context', CTX, '--sha256',
                    digest or hashlib.sha256(body).hexdigest(), str(path)]
            return subprocess.run(args, capture_output=True, timeout=55,
                                  env=dict(os.environ, BRINE_TEST_PRIVATE='not-for-guest'))

    def test_guest_boundary(self):
        result = self.invoke(b'''import assert from 'node:assert/strict';
import fs from 'node:fs'; import os from 'node:os';
assert.equal(process.getuid(),65534);
assert.deepEqual(Object.keys(os.networkInterfaces()).filter(x=>x!=='lo'),[]);
assert(!('BRINE_TEST_PRIVATE' in process.env));
assert(!fs.existsSync('/var/run/docker.sock'));
assert.match(fs.readFileSync('/proc/self/status','utf8'),/^CapEff:\\s*0+$/m);
assert.match(fs.readFileSync('/proc/self/status','utf8'),/^NoNewPrivs:\\s*1$/m);
assert.throws(()=>fs.writeFileSync('/tmp/write-test','x'),{code:'EROFS'});
console.log('guest output must not be forwarded');''')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(b'guest output', result.stdout + result.stderr)

    def test_revision_mismatch(self):
        r = self.invoke(b'process.exit(0)', digest='0'*64)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn(b'revision mismatch', r.stderr)

    def test_failure_not_success(self):
        r = self.invoke(b'process.exit(7)')
        self.assertNotEqual(r.returncode, 0)
        self.assertNotIn(b'completed offline', r.stdout)

    def test_deadline(self):
        r = self.invoke(b'setInterval(()=>{},10000)')
        self.assertNotEqual(r.returncode, 0)
        self.assertIn(b'timed out', r.stderr)


if __name__ == '__main__':
    unittest.main()
