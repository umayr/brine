package git_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// A Git stack that is not of an added repository: its edits are written into its
// folder, and committed and pushed from there.
func TestPlainFilesOfAGitStacksFolder(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	ctx := context.Background()
	origin, bare := t.TempDir(), filepath.Join(t.TempDir(), "nas.git")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	put := func(root, name, content string) {
		t.Helper()
		full := filepath.Join(root, name)
		testutil.OK(t, os.MkdirAll(filepath.Dir(full), 0o700))
		testutil.OK(t, os.WriteFile(full, []byte(content), 0o600))
	}
	git(origin, "init", "-q", "-b", "main")
	for name, content := range map[string]string{
		"compose.pkl": "a = 1\n", "lib/x.pkl": "a = 1\n", "prometheus.yml": "scrape: 1\n", "rules/disk.yml": "disk: 80\n",
		"logo.bin": "\x00\x01", "certs/server.pem": "made-up\n", ".env": "A=1\n", "Meta.json": "{}\n", "sub/meta.json": "{}\n",
	} {
		put(origin, name, content)
	}
	testutil.OK(t, os.Symlink("prometheus.yml", filepath.Join(origin, "inside")))
	testutil.OK(t, os.Symlink("../../outside", filepath.Join(origin, "outside")))
	testutil.OK(t, os.Symlink("rules", filepath.Join(origin, "linked")))
	git(origin, "add", "-A")
	git(origin, "commit", "-qm", "first")
	git(origin, "clone", "-q", "--bare", origin, bare)

	stacks := testutil.Stacks(t, t.TempDir())
	runner := gitpkg.New()
	st, err := gitpkg.CreateStack(ctx, stacks, runner, "local", "monitoring", &store.GitSource{URL: "file://" + bare, Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	repo, err := stacks.RepoDir(st.ID)
	testutil.OK(t, err)
	// What a container wrote there.
	put(repo, "data.db", "rows")
	put(repo, "rules/state", "state")

	listed := func() []string {
		t.Helper()
		st, err := stacks.Get(st.ID)
		testutil.OK(t, err)
		files, err := runner.StackFiles(ctx, stacks, st)
		testutil.OK(t, err)
		if files.More || files.Unlisted {
			t.Fatal(files)
		}
		return files.Names
	}
	if got, want := listed(), []string{"compose.pkl", "logo.bin", "prometheus.yml", "rules/disk.yml", "sub/meta.json"}; !slices.Equal(got, want) {
		t.Fatalf("listed %q, want %q", got, want)
	}

	for _, name := range []string{"data.db", "rules/state", "inside", "outside", "linked/disk.yml", "logo.bin", "api.key", "rules/.hidden", "../escape", "lib/y.pkl"} {
		if err := runner.SaveFile(ctx, stacks, st.ID, name, "mine"); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	for _, name := range []string{"data.db", "rules/state", "linked/disk.yml"} {
		if err := runner.RemoveFile(ctx, stacks, st.ID, name); err == nil {
			t.Errorf("%s was deleted", name)
		}
	}
	testutil.OK(t, runner.SaveFile(ctx, stacks, st.ID, "prometheus.yml", "scrape: 2\n"))
	testutil.OK(t, runner.SaveFile(ctx, stacks, st.ID, "conf/new/nginx.conf", "server {}\n"))
	testutil.OK(t, runner.SaveFile(ctx, stacks, st.ID, "conf/new/nginx.conf", "server { }\n"))
	testutil.OK(t, runner.RemoveFile(ctx, stacks, st.ID, "rules/disk.yml"))
	if got := listed(); !slices.Contains(got, "conf/new/nginx.conf") || slices.Contains(got, "rules/disk.yml") {
		t.Fatal("listed", got)
	}
	own, err := stacks.GitSourceFiles(st.ID)
	testutil.OK(t, err)
	if !slices.Contains(own, "conf/new/nginx.conf") || slices.Contains(own, "data.db") {
		t.Fatal("a deploy takes", own)
	}
	st, err = stacks.Get(st.ID)
	testutil.OK(t, err)
	review, err := runner.ReviewCommit(ctx, repo, "main", st.EditorFiles())
	testutil.OK(t, err)
	testutil.OK(t, runner.CommitAndPush(ctx, repo, "main", review.Token, "plain files", st.EditorFiles(), &strings.Builder{}))
	if got := git(bare, "diff-tree", "-r", "--name-status", "--no-commit-id", "main"); got != "A\tconf/new/nginx.conf\nM\tprometheus.yml\nD\trules/disk.yml\n" {
		t.Errorf("the commit has %q", got)
	}
}
