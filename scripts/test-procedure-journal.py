import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from procedure_journal import journal, reserve

HERE = Path(__file__).resolve().parent
CTX = os.environ.get('BRINE_PROCEDURE_TEST_CONTEXT')


class Receipts(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        with journal(self.dir, init=True): pass

    def ctl(self,*args,ok=True):
        r = subprocess.run([sys.executable,HERE/'procedure_journal.py',self.dir,*args],capture_output=True)
        self.assertEqual(r.returncode==0,ok,r.stderr)
        return r.stdout

    def test_crash_overlap_and_no_replay(self):
        args = ('job:1','ctx','a'*64,'image','container')
        child_script = ('import sys; from procedure_journal import journal,reserve\n'
                        'with journal(sys.argv[1]) as db:\n'
                        '    reserve(db,*sys.argv[2:]); print("reserved",flush=True); sys.stdin.read(1)')
        with subprocess.Popen([sys.executable,'-c',child_script,self.dir,*args],cwd=HERE,
                              stdin=subprocess.PIPE,stdout=subprocess.PIPE) as child:
            try:
                self.assertEqual(child.stdout.readline(),b'reserved\n')
                self.ctl('acknowledge-unknown','job:1',ok=False)
                self.assertEqual(json.loads(self.ctl('history'))['state'],'running')
            finally:
                child.kill(); child.wait(timeout=5)
        with journal(self.dir) as db:
            with self.assertRaisesRegex(ValueError,'unresolved'): reserve(db,'job:2',*args[1:])
        self.assertEqual(json.loads(self.ctl('history'))['state'],'unknown')
        self.ctl('acknowledge-unknown','job:1')
        self.assertEqual(json.loads(self.ctl('history'))['state'],'inspected_unknown')
        with journal(self.dir) as db:
            with self.assertRaisesRegex(ValueError,'no replay'): reserve(db,*args)
            reserve(db,'job:2',*args[1:])

    def test_does_not_reinitialize_or_follow_redirected_file(self):
        self.ctl('init',ok=False)
        file=self.dir/'runs.sqlite'; file.rename(self.dir/'original');file.symlink_to(self.dir/'original')
        self.ctl('history',ok=False)

    @unittest.skipUnless(CTX,'requires dedicated Docker context')
    def test_real_guest_outcomes(self):
        for num,exit_code in enumerate((0,7)):
            data=f'process.exit({exit_code})'.encode(); revision=hashlib.sha256(data).hexdigest()
            path=self.dir/'test.mjs';path.write_bytes(data)
            args=[sys.executable,HERE/'run-offline-procedure.py','--context',CTX,'--journal',self.dir,'--run-id',f'slot:{num}','--sha256',revision,path]
            r=subprocess.run(args,capture_output=True,timeout=45)
            self.assertEqual(r.returncode==0,exit_code==0,r.stderr)
            replay=subprocess.run(args,capture_output=True,timeout=5)
            self.assertNotEqual(replay.returncode,0);self.assertIn(b'no replay',replay.stderr)
            rows=[json.loads(s) for s in self.ctl('history').splitlines()]
            self.assertEqual(len(rows),num+1);self.assertEqual(rows[0]['revision'],revision)
            self.assertEqual(rows[0]['state'],'failed' if exit_code else 'succeeded')

if __name__=='__main__': unittest.main()
