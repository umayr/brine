package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Git diagnostics are trusted-operator data, not a redacted secret channel.
// Unlike Dill, Git intentionally inherits service environment/config/helpers.
// Drive the marker from an actual fake Git stderr producer to durable meta.json,
// then prove a successful pull clears the outcome.
func TestDiagnosticSentinelGitFailurePersisted(t *testing.T) {
	const marker = "synthetic-deployment-git-diagnostic"
	t.Setenv("BRINE_SYNTHETIC_GIT_DIAGNOSTIC", marker)
	dir := t.TempDir()
	root := filepath.Join(dir, "state")
	st, err := testutil.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = st.CreateFromGit("demo", "", "demo", &store.GitSource{URL: "synthetic-never-fetched"}, ""); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "git")
	fail := filepath.Join(dir, "fail")
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
while [ "$1" = '-c' ]; do shift 2; done
if [ "$1" = --git-dir=.git ]; then shift; fi
printf '%%s\n' "$1" >> %q
case "$1" in
 status) exit 0;;
 rev-parse) echo synthetic-commit; exit 0;;
 fetch) if [ -e %q ]; then printf '%%s\n' "$BRINE_SYNTHETIC_GIT_DIAGNOSTIC" >&2; exit 2; fi; exit 0;;
 --literal-pathspecs) exit 0;;
 merge) exit 0;;
 rev-list) echo 0; exit 0;;
esac
exit 9
`, calls, fail)
	if err = os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(fail, []byte("fail"), 0600); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{Binary: bin}
	if _, _, err = PullAndRecord(context.Background(), runner, st, "demo", repo, &store.GitSource{}); err == nil {
		t.Fatal("failing pull reported success")
	}
	got, err := st.Get("demo")
	if err != nil || !strings.Contains(got.Git.SyncError, marker) {
		t.Fatal("Git stderr did not reach stored outcome")
	}
	metaFound := false
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "meta.json" {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		if bytes.Contains(b, []byte(marker)) {
			metaFound = true
		}
		return nil
	})
	if err != nil || !metaFound {
		t.Fatal("diagnostic missing from durable meta.json")
	}
	b, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(b), "fetch") {
		t.Fatal("diagnostic producer not exercised")
	}
	if err = os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	if _, _, err = PullAndRecord(context.Background(), runner, st, "demo", repo, &store.GitSource{}); err != nil {
		t.Fatal(err)
	}
	reopened, err := testutil.NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err = reopened.Get("demo")
	if err != nil || got.Git.SyncError != "" || got.Git.LastCommit != "synthetic-commit" {
		t.Fatal("successful sync did not durably clear failure")
	}
}
