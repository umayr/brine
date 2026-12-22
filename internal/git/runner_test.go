package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}
func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitCmd(t, dir, "init")
	gitCmd(t, dir, "config", "user.email", "test@example.com")
	gitCmd(t, dir, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "add", "file")
	gitCmd(t, dir, "commit", "-m", "initial")
	return dir
}

// An ext:: URL runs a command, so it is refused even when the environment or
// the Git configuration allows it.
func TestExtTransportIsRefused(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "ext:file")
	marker := filepath.Join(t.TempDir(), "ran")
	url := "ext::sh -c touch% " + marker
	// Without the Runner's allowlist the command runs.
	control := exec.Command("git", "ls-remote", url)
	_ = control.Run()
	if err := os.Remove(marker); err != nil {
		t.Fatalf("the control command did not run: %v", err)
	}
	if err := New().Clone(context.Background(), url, "main", filepath.Join(t.TempDir(), "clone")); err == nil {
		t.Fatal("an ext:: clone succeeded")
	}
	source := repo(t)
	gitCmd(t, source, "remote", "add", "origin", url)
	branch := strings.TrimSpace(gitCmd(t, source, "branch", "--show-current"))
	gitCmd(t, source, "config", "branch."+branch+".remote", "origin")
	gitCmd(t, source, "config", "branch."+branch+".merge", "refs/heads/"+branch)
	if _, err := New().Pull(context.Background(), source); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("an ext:: pull was not refused: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the ext:: command ran: %v", err)
	}
}

func TestShortRefDoesNotReadEnclosingRepository(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	parent := repo(t)
	workspace := filepath.Join(parent, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(gitCmd(t, parent, "rev-parse", "--short", "HEAD"))
	ctx := context.Background()
	r := New()
	if got, err := r.ShortRef(ctx, workspace); err == nil || got != "" {
		t.Fatalf("workspace without Git metadata: ref = %q, err = %v; enclosing ref is %q", got, err, want)
	}
	linked := filepath.Join(t.TempDir(), "worktree")
	gitCmd(t, parent, "worktree", "add", "--detach", linked, "HEAD")
	for _, root := range []string{parent, linked} {
		if got, err := r.ShortRef(ctx, root); err != nil || got != want {
			t.Fatalf("workspace root %s: ref = %q, err = %v; want %q", root, got, err, want)
		}
	}
}

func TestPullBlocksDirtyAndStatusErrors(t *testing.T) {
	dir := repo(t)
	r := New()
	ctx := context.Background()
	for _, mode := range []string{"unstaged", "staged"} {
		name := "file"
		if err := os.WriteFile(filepath.Join(dir, name), []byte("local"), 0600); err != nil {
			t.Fatal(err)
		}
		if mode == "staged" {
			gitCmd(t, dir, "add", "file")
		}
		head := gitCmd(t, dir, "rev-parse", "HEAD")
		index := gitCmd(t, dir, "ls-files", "--stage")
		status := gitCmd(t, dir, "status", "--porcelain")
		if _, err := r.Pull(ctx, dir); err == nil || !strings.Contains(err.Error(), "uncommitted local changes") {
			t.Fatalf("%s: got %v", mode, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != "local" {
			t.Fatalf("%s: content %q, %v", mode, data, err)
		}
		if gitCmd(t, dir, "rev-parse", "HEAD") != head || gitCmd(t, dir, "ls-files", "--stage") != index || gitCmd(t, dir, "status", "--porcelain") != status {
			t.Fatalf("%s: pull changed repository", mode)
		}
		gitCmd(t, dir, "reset", "--hard", "HEAD")
	}
	if _, err := r.Pull(ctx, t.TempDir()); err == nil || !strings.Contains(err.Error(), "check working tree") {
		t.Fatalf("status error: %v", err)
	}
	if _, err := r.Pull(ctx, dir); err == nil {
		t.Fatal("expected pull error without upstream")
	}
}
func TestPushDoesNotStageUntrackedOrUnstaged(t *testing.T) {
	dir := repo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitCmd(t, dir, "init", "--bare", remote)
	gitCmd(t, dir, "remote", "add", "origin", remote)
	gitCmd(t, dir, "push", "-u", "origin", "HEAD")
	os.WriteFile(filepath.Join(dir, "file"), []byte("staged"), 0600)
	gitCmd(t, dir, "add", "file")
	os.WriteFile(filepath.Join(dir, "file"), []byte("unstaged"), 0600)
	os.WriteFile(filepath.Join(dir, "other"), []byte("untracked"), 0600)
	var output bytes.Buffer
	if err := New().Push(context.Background(), dir, "change", &output); err != nil {
		t.Fatal(err)
	}
	if got := gitCmd(t, remote, "show", "HEAD:file"); got != "staged" {
		t.Fatalf("remote content = %q", got)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || string(data) != "unstaged" {
		t.Fatalf("working content = %q, %v", data, err)
	}
	if got := gitCmd(t, dir, "status", "--porcelain"); !strings.Contains(got, " M file") || !strings.Contains(got, "?? other") {
		t.Fatalf("untracked file was staged: %s", got)
	}
}

func TestPullFastForwardsCleanRepository(t *testing.T) {
	source := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	os.WriteFile(filepath.Join(source, "file"), []byte("upstream"), 0600)
	gitCmd(t, source, "commit", "-am", "upstream")
	changed, err := New().Pull(context.Background(), clone)
	if err != nil || !changed {
		t.Fatalf("pull: changed=%v err=%v", changed, err)
	}
	changed, err = New().Pull(context.Background(), clone)
	if err != nil || changed {
		t.Fatalf("second pull: changed=%v err=%v", changed, err)
	}
}

func TestRunnerDisablesConfiguredHooks(t *testing.T) {
	dir := repo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	gitCmd(t, dir, "init", "--bare", remote)
	gitCmd(t, dir, "remote", "add", "origin", remote)
	gitCmd(t, dir, "push", "-u", "origin", "HEAD")
	hooks := t.TempDir()
	marker := filepath.Join(t.TempDir(), "hook-ran")
	for _, name := range []string{"pre-commit", "prepare-commit-msg", "commit-msg", "post-commit", "pre-push"} {
		if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	gitCmd(t, dir, "config", "core.hooksPath", hooks)
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "add", "file")
	var output bytes.Buffer
	if err := New().Push(context.Background(), dir, "change", &output); err != nil {
		t.Fatalf("push: %v; output: %s", err, output.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("hook ran or marker stat failed: %v", err)
	}
	if got := gitCmd(t, remote, "show", "HEAD:file"); got != "changed" {
		t.Fatalf("remote content = %q", got)
	}
}

func TestCloneSuppressesTemplatePostCheckoutHook(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	branch := strings.TrimSpace(gitCmd(t, source, "branch", "--show-current"))
	template := t.TempDir()
	hooks := filepath.Join(template, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "hook-ran")
	t.Setenv("BRINE_TEST_HOOK_MARKER", marker)
	t.Setenv("GIT_TEMPLATE_DIR", template)
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch \"$BRINE_TEST_HOOK_MARKER\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Verify the template is effective without the Runner's override.
	gitCmd(t, "", "clone", source, filepath.Join(t.TempDir(), "control"))
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("control hook did not run: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if err := New().Clone(context.Background(), source, branch, clone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("hook ran or marker stat failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(clone, "file")); err != nil || string(data) != "initial" {
		t.Fatalf("clone content = %q, %v", data, err)
	}
}

func TestPullSuppressesPostMergeHook(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	t.Setenv("BRINE_TEST_HOOK_MARKER", marker)
	if err := os.WriteFile(filepath.Join(clone, ".git", "hooks", "post-merge"), []byte("#!/bin/sh\ntouch \"$BRINE_TEST_HOOK_MARKER\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "file"), []byte("upstream"), 0600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, source, "commit", "-am", "upstream")
	changed, err := New().Pull(context.Background(), clone)
	if err != nil || !changed {
		t.Fatalf("pull: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("hook ran or marker stat failed: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(clone, "file")); err != nil || string(data) != "upstream" {
		t.Fatalf("pull content = %q, %v", data, err)
	}
	// Confirm the installed hook runs for an ordinary fast-forward pull.
	if err := os.WriteFile(filepath.Join(source, "file"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, source, "commit", "-am", "second")
	gitCmd(t, clone, "pull", "--ff-only")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("control hook did not run: %v", err)
	}
}

func TestHasChangesCanExecuteConfiguredFsmonitor(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir := repo(t)
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	t.Setenv("BRINE_TEST_HOOK_MARKER", marker)
	hook := filepath.Join(t.TempDir(), "fsmonitor")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch \"$BRINE_TEST_HOOK_MARKER\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, dir, "config", "core.fsmonitor", hook)
	if _, err := New().HasChanges(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("configured fsmonitor did not execute: %v", err)
	}
}

// Data a container wrote to a relative bind mount in the checkout is untracked:
// it does not block a pull, the pull leaves it as it was, and the page still
// counts it as an uncommitted change.
func TestPullIgnoresUntrackedBindData(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	data := filepath.Join(clone, "data")
	if err := os.MkdirAll(filepath.Join(data, "base"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "base", "rows"), []byte("ROWS"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(source, "file"), []byte("upstream"), 0o600)
	gitCmd(t, source, "commit", "-am", "upstream")
	r := New()
	changed, err := r.Pull(context.Background(), clone)
	if err != nil || !changed {
		t.Fatalf("pull with bind data: changed=%v err=%v", changed, err)
	}
	if body, err := os.ReadFile(filepath.Join(clone, "file")); err != nil || string(body) != "upstream" {
		t.Fatalf("pulled file: %q %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(data, "base", "rows")); err != nil || string(body) != "ROWS" {
		t.Fatalf("bind data after the pull: %q %v", body, err)
	}
	if dirty, err := r.HasChanges(context.Background(), clone); err != nil || !dirty {
		t.Fatalf("untracked data no longer counted as a change: %v %v", dirty, err)
	}
}

// An incoming tracked file that would overwrite an untracked one is still
// refused, and the untracked file is kept.
func TestPullRefusesToOverwriteAnUntrackedFile(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	if err := os.WriteFile(filepath.Join(clone, "app.env"), []byte("LOCAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(source, "app.env"), []byte("UPSTREAM"), 0o600)
	gitCmd(t, source, "add", "app.env")
	gitCmd(t, source, "commit", "-m", "add app.env")
	head := gitCmd(t, clone, "rev-parse", "HEAD")
	if _, err := New().Pull(context.Background(), clone); err == nil {
		t.Fatal("a pull overwrote an untracked file")
	}
	if body, err := os.ReadFile(filepath.Join(clone, "app.env")); err != nil || string(body) != "LOCAL" {
		t.Fatalf("untracked file after the refused pull: %q %v", body, err)
	}
	if gitCmd(t, clone, "rev-parse", "HEAD") != head {
		t.Fatal("the refused pull moved HEAD")
	}
}

// Git replaces an ignored file with an incoming tracked file of the same name,
// and bind-mount data is usually in an ignored folder. The pull refuses, names
// the file and keeps it; once the file is gone the same pull goes through.
func TestPullRefusesToOverwriteAnIgnoredFile(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	os.WriteFile(filepath.Join(source, ".gitignore"), []byte("data/\n"), 0o600)
	gitCmd(t, source, "add", ".gitignore")
	gitCmd(t, source, "commit", "-m", "ignore data")
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	if err := os.MkdirAll(filepath.Join(clone, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, "data", "x"), []byte("ROWS"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(source, "data"), 0o700)
	os.WriteFile(filepath.Join(source, "data", "x"), []byte("UPSTREAM"), 0o600)
	gitCmd(t, source, "add", "-f", "data/x")
	gitCmd(t, source, "commit", "-m", "track data/x")
	head := gitCmd(t, clone, "rev-parse", "HEAD")
	r := New()
	if _, err := r.Pull(context.Background(), clone); err == nil || !strings.Contains(err.Error(), "data/x") {
		t.Fatalf("pull over an ignored file: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(clone, "data", "x")); err != nil || string(body) != "ROWS" {
		t.Fatalf("ignored file after the refused pull: %q %v", body, err)
	}
	if gitCmd(t, clone, "rev-parse", "HEAD") != head {
		t.Fatal("the refused pull moved HEAD")
	}
	if err := os.Remove(filepath.Join(clone, "data", "x")); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.Pull(context.Background(), clone); err != nil || !changed {
		t.Fatalf("pull once the path is free: %v %v", changed, err)
	}
	if body, err := os.ReadFile(filepath.Join(clone, "data", "x")); err != nil || string(body) != "UPSTREAM" {
		t.Fatalf("incoming file: %q %v", body, err)
	}
}

// A branch without an upstream is refused, as `git pull` refuses it, rather
// than fast-forwarded to whatever was fetched first.
func TestPullRefusesABranchWithoutAnUpstream(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	source := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, "", "clone", source, clone)
	gitCmd(t, clone, "switch", "-q", "-c", "local")
	gitCmd(t, source, "commit", "-q", "--allow-empty", "-m", "upstream")
	head := gitCmd(t, clone, "rev-parse", "HEAD")
	if _, err := New().Pull(context.Background(), clone); err == nil {
		t.Fatal("a branch without an upstream was pulled")
	}
	if gitCmd(t, clone, "rev-parse", "HEAD") != head {
		t.Fatal("the refused pull moved HEAD")
	}
}

// Only what Git tracks under the folder is listed, relative to it: not an
// untracked file, not data a container wrote there, not a submodule, and not
// a file of another folder.
func TestTrackedFilesListsOnlyTheFoldersSource(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	dir := repo(t)
	for name, body := range map[string]string{"apps/db/main.pkl": "x", "apps/db/conf/db.env": "A=1", "apps/web/main.pkl": "x", "apps/db/name with space.pkl": "x"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitCmd(t, dir, "add", "apps")
	head := strings.TrimSpace(gitCmd(t, dir, "rev-parse", "HEAD"))
	gitCmd(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+head+",apps/db/vendor")
	gitCmd(t, dir, "commit", "-m", "apps")
	if err := os.MkdirAll(filepath.Join(dir, "apps", "db", "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps", "db", "data", "rows"), []byte("ROWS"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "apps", "db", "new.pkl"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New()
	got, err := r.TrackedFiles(context.Background(), dir, "apps/db")
	if err != nil {
		t.Fatal(err)
	}
	want := "conf/db.env|main.pkl|name with space.pkl"
	if strings.Join(got, "|") != want {
		t.Fatalf("tracked = %q, want %s", got, want)
	}
	// The folder is stored as typed.
	for _, typed := range []string{"./apps/db", "apps//db", "apps/db/", "./apps/./db/"} {
		got, err := r.TrackedFiles(context.Background(), dir, typed)
		if err != nil || strings.Join(got, "|") != want {
			t.Fatalf("folder %q: %q %v", typed, got, err)
		}
	}
	// A pathspec is taken literally.
	if got, err := r.TrackedFiles(context.Background(), dir, "apps/*"); err != nil || len(got) != 0 {
		t.Fatalf("a glob matched: %q %v", got, err)
	}
	all, err := r.TrackedFiles(context.Background(), dir, "")
	if err != nil || len(all) != 5 || all[0] != "apps/db/conf/db.env" || all[4] != "file" {
		t.Fatalf("whole checkout: %q %v", all, err)
	}
	if _, err := r.TrackedFiles(context.Background(), t.TempDir(), ""); err == nil {
		t.Fatal("a folder without Git metadata was listed")
	}
}
