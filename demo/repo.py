"""Make the bare repository the lab serves, with a few commits from the last days.

    repo.py SOURCE_FOLDER BARE_REPOSITORY
"""

import os
import shutil
import subprocess
import sys
import tempfile
import time

source, bare = sys.argv[1], sys.argv[2]


def git(*args, days=0):
    date = f"{int(time.time()) - days * 86400 - 5000} +0100"
    env = {**os.environ, "GIT_AUTHOR_NAME": "maya", "GIT_AUTHOR_EMAIL": "maya@example.com",
           "GIT_COMMITTER_NAME": "maya", "GIT_COMMITTER_EMAIL": "maya@example.com",
           "GIT_AUTHOR_DATE": date, "GIT_COMMITTER_DATE": date, "GIT_CONFIG_GLOBAL": "/dev/null"}
    subprocess.run(["git", *args], check=True, env=env, capture_output=True)


git("init", "--bare", "--initial-branch=main", bare)
git("-C", bare, "config", "http.receivepack", "true")
with tempfile.TemporaryDirectory() as work:
    git("init", "--initial-branch=main", work)
    for days, folder, message in [(19, "notes", "notes: add memos"), (6, "home", "home: a start page")]:
        shutil.copytree(os.path.join(source, folder), os.path.join(work, folder))
        git("-C", work, "add", "-A")
        git("-C", work, "commit", "-m", message, days=days)
    git("-C", work, "push", bare, "main")
