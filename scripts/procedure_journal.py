"""Private, local POSIX run receipts. One active journalled invocation per directory."""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import json
import os
from pathlib import Path
import re
import sqlite3
import stat
import sys


def stamp():
    return datetime.now(timezone.utc).isoformat(timespec='microseconds')


def identifier(value):
    if not re.fullmatch('[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}', value):
        raise ValueError('expected a non-secret run ID (1–128 characters)')
    return value


@contextmanager
def journal(directory, *, init=False, readonly=False):
    # Operator supplies a stable private directory on a local filesystem; do
    # not support shared/network filesystems or mutually untrusted same-UID users.
    path = Path(directory).absolute()
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        st = os.fstat(fd)
        if st.st_uid != os.getuid() or stat.S_IMODE(st.st_mode) != 0o700:
            raise ValueError('journal directory must be owned by caller and mode 0700')
        if not readonly:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise ValueError('journal busy; no run admitted') from None
        file = path / 'runs.sqlite'
        if init:
            os.close(os.open(file, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
        st = file.lstat()
        if not stat.S_ISREG(st.st_mode) or st.st_uid != os.getuid() or st.st_nlink != 1 or stat.S_IMODE(st.st_mode) != 0o600:
            raise ValueError('unsafe journal file; no run admitted')
        db = sqlite3.connect(file.as_uri() + ('?mode=ro' if readonly else '?mode=rw'), uri=True)
        try:
            db.row_factory = sqlite3.Row
            if not readonly:
                db.execute('PRAGMA synchronous=FULL')
            if init:
                with db:
                    db.execute('BEGIN IMMEDIATE')
                    db.execute('CREATE TABLE runs(id TEXT PRIMARY KEY, context TEXT NOT NULL, revision TEXT NOT NULL, image TEXT NOT NULL, container TEXT NOT NULL, state TEXT NOT NULL, started TEXT NOT NULL, updated TEXT NOT NULL)')
                    db.execute('PRAGMA user_version=1')
                os.fsync(fd)
            if db.execute('PRAGMA user_version').fetchone()[0] != 1:
                raise ValueError('unsupported or incomplete journal; inspect before use')
            if not readonly:
                # The exclusive lock proves no cooperating supervisor is live.
                # It does not prove that a disconnected guest stopped.
                with db:
                    db.execute("UPDATE runs SET state='unknown', updated=? WHERE state='running'", (stamp(),))
            yield db
        finally:
            db.close()
    finally:
        os.close(fd)


class ReservationRefused(ValueError):
    """No new receipt or guest was created by this invocation."""


def reserve(db, run_id, context, revision, image, container):
    identifier(run_id)
    with db:
        if db.execute('SELECT 1 FROM runs WHERE id=?', (run_id,)).fetchone():
            raise ReservationRefused('run ID already reserved; no replay')
        if db.execute("SELECT 1 FROM runs WHERE state IN ('running','unknown')").fetchone():
            raise ReservationRefused('unresolved run; inspect before proceeding')
        if db.execute('SELECT count(*) FROM runs').fetchone()[0] >= 10000:
            raise ReservationRefused('journal full; no run admitted')
        now = stamp()
        db.execute('INSERT INTO runs VALUES (?,?,?,?,?,?,?,?)', (run_id, context, revision, image, container, 'running', now, now))


def finish(db, run_id, state):
    if state not in ('succeeded', 'failed', 'unknown'):
        raise ValueError('invalid result')
    with db:
        if db.execute("UPDATE runs SET state=?,updated=? WHERE id=? AND state='running'", (state,stamp(),run_id)).rowcount != 1:
            raise RuntimeError('receipt update not confirmed')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('directory'); p.add_argument('action', choices=('init','history','acknowledge-unknown')); p.add_argument('id',nargs='?')
    a = p.parse_args()
    if (a.action == 'acknowledge-unknown') != (a.id is not None): p.error('supply a run ID only when acknowledging an inspected unknown result')
    with journal(a.directory,init=a.action=='init',readonly=a.action=='history') as db:
        if a.action=='history':
            for row in db.execute('SELECT * FROM runs ORDER BY rowid DESC'):
                print(json.dumps(dict(row)))
        elif a.action=='acknowledge-unknown':
            with db:
                if db.execute("UPDATE runs SET state='inspected_unknown',updated=? WHERE id=? AND state='unknown'", (stamp(),identifier(a.id))).rowcount!=1:
                    raise ValueError('not an unresolved run')

if __name__=='__main__':
    try: main()
    except (OSError,sqlite3.Error,ValueError,RuntimeError) as e: sys.exit(str(e))
