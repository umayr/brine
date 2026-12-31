package store_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func gitStack(t *testing.T, st *store.FSStore, name string, auto bool) {
	t.Helper()
	repo, _ := st.RepoDir(store.StackID(name))
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main", AutoDeploy: auto}
	if _, err := st.CreateFromGit(store.StackID(name), "", name, src, "compose.pkl"); err != nil {
		t.Fatal(err)
	}
}

func TestSetHostIsDurableAndValidated(t *testing.T) {
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("web", "x\n"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("web", "../h"); err == nil {
		t.Fatal("a path was accepted as a host id")
	}
	if err := st.SetHost("web", "h1"); err != nil {
		t.Fatal(err)
	}
	again, _ := testutil.NewFSStore(dir)
	if got, _ := again.Get("web"); got.Host != "h1" {
		t.Fatalf("host after reopening = %q", got.Host)
	}
	if err := st.SetHost("web", ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Get("web"); got.Host != "" {
		t.Fatalf("host = %q", got.Host)
	}
	if err := st.SetHost("missing", "h1"); err == nil {
		t.Fatal("a missing stack was given a host")
	}
}

// Git auto-deploy works for host stacks as for local ones, so a stack keeps it
// when it moves to a host, and a host stack can turn it on.
func TestHostStacksKeepAutoDeploy(t *testing.T) {
	st, _ := testutil.NewFSStore(t.TempDir())
	gitStack(t, st, "auto", true)
	if err := st.SetHost("auto", "h1"); err != nil {
		t.Fatalf("moving a stack with auto-deploy: %v", err)
	}
	if got, _ := st.Get("auto"); got.Host != "h1" || !got.Git.AutoDeploy {
		t.Fatalf("moved: %+v", got)
	}
	gitStack(t, st, "plain", false)
	if err := st.SetHost("plain", "h1"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Get("plain")
	src := *got.Git
	src.AutoDeploy = true
	if err := st.UpdateGitSource("plain", &src); err != nil {
		t.Fatalf("enabling auto-deploy on a host stack: %v", err)
	}
	if got, _ = st.Get("plain"); !got.Git.AutoDeploy {
		t.Fatal("auto-deploy was not saved")
	}
}

// A stack saved by a release that could say it needs no backup still loads.
func TestAStackSavedWithBackupNotNeededLoads(t *testing.T) {
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
	testutil.OK(t, err)
	_, err = st.Create("web", "x\n")
	testutil.OK(t, err)
	testutil.OK(t, st.SetHost("web", "h1"))
	var at []string
	testutil.OK(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "meta.json" {
			at = append(at, path)
		}
		return err
	}))
	if len(at) != 1 {
		t.Fatal("meta.json:", at)
	}
	data, err := os.ReadFile(at[0])
	testutil.OK(t, err)
	old := bytes.Replace(data, []byte("{"), []byte(`{"backup_not_needed":true,`), 1)
	testutil.OK(t, os.WriteFile(at[0], old, 0o600))
	again, err := testutil.NewFSStore(dir)
	testutil.OK(t, err)
	if got, err := again.Get("web"); err != nil || got.Host != "h1" {
		t.Fatalf("%+v %v", got, err)
	}
}

// The backup job is kept with the stack, and stays when it moves to a host.
func TestAMovedStackKeepsItsBackupJob(t *testing.T) {
	dir := t.TempDir()
	st, err := testutil.NewFSStore(dir)
	testutil.OK(t, err)
	_, err = st.Create("web", "x\n")
	testutil.OK(t, err)
	testutil.OK(t, st.SetBackupJob("web", "dump"))
	testutil.OK(t, st.SetHost("web", "h1"))
	again, err := testutil.NewFSStore(dir)
	testutil.OK(t, err)
	if got, err := again.Get("web"); err != nil || got.Host != "h1" || got.BackupJob != "dump" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := st.SetBackupJob("missing", "dump"); err == nil {
		t.Fatal("chosen for no stack")
	}
}
