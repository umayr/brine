package repos

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// changeRig has the stack web of a bare repository that allows changes, and db
// beside it. origin is a clone from which others push.
type changeRig struct {
	*rig
	bare, id string
}

func newChangeRig(t *testing.T) *changeRig {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := &changeRig{rig: newRig(t, map[string]string{"web/compose.pkl": recipe, "web/lib.pkl": "a = 1\n", "db/compose.pkl": recipe, "web/run.pkl": "x = 1\n"})}
	if err := os.Chmod(filepath.Join(r.origin, "web", "run.pkl"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.git("commit", "-qam", "mode")
	r.bare = filepath.Join(t.TempDir(), "homelab.git")
	r.git("clone", "-q", "--bare", r.origin, r.bare)
	r.git("remote", "add", "origin", r.bare)
	repo, err := r.s.Connect(context.Background(), Spec{URL: "file://" + r.bare})
	if err != nil {
		t.Fatal(err)
	}
	r.id = repo.ID
	for _, name := range []string{"web", "db"} {
		if _, err := r.s.Add(context.Background(), r.id, name, name, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.s.SetAllowChanges(r.id, true); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *changeRig) stack(name string) *store.Stack {
	r.t.Helper()
	st, err := r.stacks.Get(store.StackID(name))
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

func (r *changeRig) write(file, text string) {
	r.t.Helper()
	if err := r.s.WriteFile(context.Background(), r.stack("web"), file, text, "alice"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *changeRig) token() string {
	r.t.Helper()
	review, err := r.s.Review(context.Background(), r.stack("web"))
	if err != nil {
		r.t.Fatal(err)
	}
	return review.Token
}

func (r *changeRig) push() error {
	r.t.Helper()
	return r.s.Push(context.Background(), r.stack("web"), r.token(), "my message")
}

// others commits files from the other clone and pushes them.
func (r *changeRig) others(files map[string]string) {
	r.t.Helper()
	r.git("pull", "-q", "--ff-only", "origin", "main")
	r.commit(files)
	r.git("push", "-q", "origin", "main")
}

func (r *changeRig) inBare(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", r.bare}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// hook makes a hook of the bare repository.
func (r *changeRig) hook(name, script string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.bare, "hooks", name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		r.t.Fatal(err)
	}
}

// shared is everything in the shared checkout that a failed push could leave.
func (r *changeRig) shared() string {
	r.t.Helper()
	var out strings.Builder
	dir := r.s.checkout(r.id)
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"for-each-ref"}, {"ls-files", "--stage"}, {"status", "--porcelain", "--ignored"}, {"count-objects", "-v"}, {"fsck", "--no-progress"}} {
		got, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			r.t.Fatalf("git %v: %v\n%s", args, err, got)
		}
		out.Write(got)
	}
	return out.String()
}

func (r *changeRig) change() Change {
	r.t.Helper()
	c, err := r.s.Change(r.stack("web"))
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

func (r *changeRig) none() {
	r.t.Helper()
	if _, err := r.s.Change(r.stack("web")); !errors.Is(err, ErrNoChange) {
		r.t.Fatalf("a change is still pending: %v", err)
	}
}

func TestAChangeIsPushedAsOneCommitOfItsFiles(t *testing.T) {
	r := newChangeRig(t)
	ctx := context.Background()
	before := r.inBare("rev-parse", "main")
	edited := recipe + "// edited\n"
	r.write("compose.pkl", edited)
	r.write("new.pkl", "b = 2\n")
	r.write("run.pkl", "x = 2\n")
	if err := r.s.DeleteFile(ctx, r.stack("web"), "lib.pkl", "bob"); err != nil {
		t.Fatal(err)
	}
	if r.read("web", "compose.pkl") != recipe {
		t.Fatal("what was typed is the stack's source before it was pushed")
	}
	if moved := r.sync(r.id); len(moved) != 0 {
		t.Fatalf("a sync moved %v", moved)
	}
	// Somebody else's commit to other files does not matter.
	token := r.token()
	r.others(map[string]string{"db/compose.pkl": recipe + "// theirs\n"})
	theirs := r.inBare("rev-parse", "main")
	if err := r.s.Push(ctx, r.stack("web"), token, " my message\n"); err != nil {
		t.Fatal(err)
	}
	if got := r.inBare("log", "--format=%P %s %an <%ae>", "-1", "main"); got != theirs+" my message Brine <brine@localhost>" {
		t.Fatalf("commit = %q", got)
	}
	if got := r.inBare("diff", "--name-status", theirs, "main"); got != "M\tweb/compose.pkl\nD\tweb/lib.pkl\nA\tweb/new.pkl\nM\tweb/run.pkl" {
		t.Fatalf("files = %q", got)
	}
	if !strings.HasPrefix(r.inBare("ls-tree", "main", "web/run.pkl"), "100755") || r.inBare("rev-list", "--count", "main", "^"+before) != "2" {
		t.Fatal("the mode or the history is not as expected")
	}
	if moved := r.sync(r.id); !slices.Equal(moved, []string{"web", "db"}) && !slices.Equal(moved, []string{"db", "web"}) {
		t.Fatalf("moved %v", moved)
	}
	r.none()
	if r.read("web", "compose.pkl") != edited || r.read("web", "new.pkl") != "b = 2\n" {
		t.Fatal("the stack did not take what was pushed")
	}
	if who, err := r.stacks.Changers("web"); err != nil || !slices.Equal(who, []string{"alice", "bob"}) {
		t.Fatalf("changers = %v %v", who, err)
	}
}

func TestAChangeKeepsToTheRules(t *testing.T) {
	r := newChangeRig(t)
	ctx := context.Background()
	web := r.stack("web")
	for _, file := range []string{"../db/compose.pkl", "sub/x.pkl", "/etc/x.pkl", ".git", ".git/config", "secrets.env", ".env.pkl", ""} {
		if err := r.s.WriteFile(ctx, web, file, "x", "alice"); err == nil {
			t.Errorf("%q was written", file)
		}
		if err := r.s.DeleteFile(ctx, web, file, "alice"); err == nil {
			t.Errorf("%q was deleted", file)
		}
	}
	if err := r.s.DeleteFile(ctx, web, "compose.pkl", "alice"); err == nil {
		t.Error("the entrypoint was deleted")
	}
	if err := r.s.DeleteFile(ctx, web, "never.pkl", "alice"); err == nil {
		t.Error("a file that is not there was deleted")
	}
	if err := r.s.WriteFile(ctx, web, "big.pkl", strings.Repeat("x", maxCompareBytes+1), "alice"); err == nil {
		t.Error("too much was kept")
	}
	if err := r.s.WriteFile(ctx, web, "bin.pkl", "a\x00b", "alice"); err == nil {
		t.Error("bytes were kept as text")
	}
	r.none()

	// Typed back to what it was, nothing is pending. Nor after a deleted new file.
	r.write("compose.pkl", "other")
	r.write("compose.pkl", recipe)
	r.write("new.pkl", "")
	if c := r.change(); len(c.Files) != 1 {
		t.Fatalf("%+v", c)
	}
	if err := r.s.DeleteFile(ctx, web, "new.pkl", "alice"); err != nil {
		t.Fatal(err)
	}
	r.none()

	// A link in the repository is not written through.
	if err := os.Symlink("compose.pkl", filepath.Join(r.origin, "web", "link.pkl")); err != nil {
		t.Fatal(err)
	}
	r.others(nil)
	r.sync(r.id)
	if err := r.s.WriteFile(ctx, web, "link.pkl", "x", "alice"); err == nil {
		t.Error("a link was replaced")
	}

	// Off, nothing is written or pushed, and what is pending can only be discarded.
	r.write("compose.pkl", "other")
	token := r.token()
	if err := r.s.SetAllowChanges(r.id, false); err != nil {
		t.Fatal(err)
	}
	_, review := r.s.Review(ctx, web)
	for _, err := range []error{review, r.s.WriteFile(ctx, web, "compose.pkl", "x", "alice"), r.s.DeleteFile(ctx, web, "lib.pkl", "alice"), r.s.Push(ctx, web, token, ""), r.s.Keep(ctx, web, token)} {
		if !errors.Is(err, ErrChangesOff) {
			t.Errorf("off: %v", err)
		}
	}
	if err := r.s.Discard(web); err != nil {
		t.Fatal(err)
	}
	r.none()
}

func TestAConflictChangesNothing(t *testing.T) {
	r := newChangeRig(t)
	ctx := context.Background()
	r.write("compose.pkl", recipe+"// mine\n")
	token := r.token()
	r.others(map[string]string{"web/compose.pkl": recipe + "// theirs\n"})
	theirs := r.inBare("rev-parse", "main")
	if err := r.s.Push(ctx, r.stack("web"), token, ""); !errors.Is(err, gitpkg.ErrConflict) {
		t.Fatalf("push: %v", err)
	}
	review, err := r.s.Review(ctx, r.stack("web"))
	if err != nil || !review.Conflict() || !strings.Contains(review.Files[0].Before, "// theirs") || !strings.Contains(review.Files[0].After, "// mine") {
		t.Fatalf("review = %+v %v", review, err)
	}
	if r.inBare("rev-parse", "main") != theirs || len(r.change().Files) != 1 {
		t.Fatal("a conflict changed something")
	}
	if err := r.s.Keep(ctx, r.stack("web"), token); !errors.Is(err, gitpkg.ErrReviewStale) {
		t.Fatalf("mine was put over what was not shown: %v", err)
	}
	if err := r.s.Keep(ctx, r.stack("web"), review.Token); err != nil {
		t.Fatal(err)
	}
	if err := r.s.Push(ctx, r.stack("web"), review.Token, ""); !errors.Is(err, gitpkg.ErrReviewStale) {
		t.Fatalf("pushed without another look: %v", err)
	}
	if err := r.push(); err != nil {
		t.Fatal(err)
	}
	if r.inBare("rev-parse", "main^") != theirs || r.inBare("show", "main:web/compose.pkl") != strings.TrimSpace(recipe+"// mine\n") {
		t.Fatal("mine is not on top of theirs")
	}

	// The same text from somewhere else leaves nothing to push.
	r.sync(r.id)
	r.write("lib.pkl", "a = 2\n")
	r.others(map[string]string{"web/lib.pkl": "a = 2\n"})
	if err := r.push(); !errors.Is(err, gitpkg.ErrNothingToCommit) {
		t.Fatalf("nothing to push: %v", err)
	}
}

func TestARefusedPushLeavesEverythingAsItWas(t *testing.T) {
	r := newChangeRig(t)
	r.write("compose.pkl", recipe+"// mine\n")
	tip := r.inBare("rev-parse", "main")
	token := r.token()
	shared, pending := r.shared(), r.change()
	r.hook("pre-receive", "echo protected >&2; exit 1")
	err := r.s.Push(context.Background(), r.stack("web"), token, "")
	var refused *gitpkg.Refused
	if !errors.As(err, &refused) || !strings.Contains(refused.Why, "pre-receive hook declined") {
		t.Fatalf("push: %v", err)
	}
	// Somebody pushes between the fetch and the push: refused too, never forced.
	r.hook("pre-receive", "exit 0")
	real, lookErr := exec.LookPath("git")
	if lookErr != nil {
		t.Fatal(lookErr)
	}
	bin := filepath.Join(t.TempDir(), "git")
	race := "#!/bin/sh\ncase \" $* \" in *\" push \"*) (\n" +
		"unset GIT_OBJECT_DIRECTORY GIT_INDEX_FILE; cd '" + r.bare + "'\n" +
		"'" + real + "' update-ref refs/heads/main $('" + real + "' -c user.name=t -c user.email=t@example.invalid commit-tree -p main -m race 'main^{tree}')\n" +
		");; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(bin, []byte(race), 0o700); err != nil {
		t.Fatal(err)
	}
	r.s.git = &gitpkg.Runner{Binary: bin}
	err = r.s.Push(context.Background(), r.stack("web"), token, "")
	r.s.git = gitpkg.New()
	if !errors.As(err, &refused) || !refused.Moved() {
		t.Fatalf("race: %v", err)
	}
	if r.inBare("rev-parse", "main^") != tip || r.inBare("log", "-1", "--format=%s", "main") != "race" {
		t.Fatal("the other commit is gone")
	}
	after := r.change()
	if r.shared() != shared || after.Sent != "" || after.Files["compose.pkl"] != pending.Files["compose.pkl"] || r.read("web", "compose.pkl") != recipe {
		t.Fatalf("a refused push left something: %+v\n%s\nwas\n%s", after, r.shared(), shared)
	}
	if err := r.push(); err != nil {
		t.Fatalf("the next push: %v", err)
	}
}

func TestAnUnknownPushIsSettledByAskingTheRemote(t *testing.T) {
	for name, arrives := range map[string]bool{"pre-receive": false, "post-receive": true} {
		t.Run(name, func(t *testing.T) {
			r := newChangeRig(t)
			r.write("compose.pkl", recipe+"// mine\n")
			// The remote dies before or after it took the commit, without a word.
			r.hook(name, "kill -9 $PPID")
			tip := r.inBare("rev-parse", "main")
			if err := r.push(); !errors.Is(err, gitpkg.ErrPushUnknown) {
				t.Fatalf("push: %v", err)
			}
			if c := r.change(); c.Sent == "" || c.Taken {
				t.Fatalf("%+v", c)
			}
			// Nothing is typed, discarded or sent until it is known.
			ctx, web := context.Background(), r.stack("web")
			_, review := r.s.Review(ctx, web)
			for _, err := range []error{review, r.s.WriteFile(ctx, web, "compose.pkl", "x", "alice"), r.s.Discard(web), r.s.Push(ctx, web, "", "")} {
				if !errors.Is(err, ErrUnsettled) {
					t.Errorf("unsettled: %v", err)
				}
			}
			// A remote that cannot be asked leaves it unknown.
			if err := os.Rename(r.bare, r.bare+".away"); err != nil {
				t.Fatal(err)
			}
			if _, err := r.s.Sync(ctx, r.id); err == nil || r.change().Sent == "" {
				t.Fatalf("settled without an answer: %v", err)
			}
			if err := os.Rename(r.bare+".away", r.bare); err != nil {
				t.Fatal(err)
			}
			moved, err := r.s.Sync(ctx, r.id)
			// The hook that killed its parent may still be ending.
			for range 100 {
				if err == nil || !strings.Contains(err.Error(), "still running") {
					break
				}
				time.Sleep(20 * time.Millisecond)
				moved, err = r.s.Sync(ctx, r.id)
			}
			if err != nil {
				t.Fatal(err)
			}
			if arrives {
				r.none()
				if !slices.Equal(ids(moved), []string{"web"}) || r.read("web", "compose.pkl") != recipe+"// mine\n" || r.inBare("rev-parse", "main^") != tip {
					t.Fatalf("moved %v", moved)
				}
				return
			}
			if c := r.change(); !c.Lost || c.Sent != "" || len(c.Files) != 1 || r.inBare("rev-parse", "main") != tip {
				t.Fatalf("%+v", c)
			}
			r.hook(name, "exit 0")
			if err := r.push(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestPushAndStop is no test of its own: it is Brine in another process, for
// TestAKilledPushBlocksNothing.
func TestPushAndStop(t *testing.T) {
	data := os.Getenv("BRINE_TEST_PUSH_DATA")
	if data == "" {
		t.Skip("only run by another test")
	}
	stacks, err := testutil.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	s := New(data, stacks, &gitpkg.Runner{Binary: os.Getenv("BRINE_TEST_PUSH_GIT")}, nil, func(context.Context, store.StackID) (func(), error) { return func() {}, nil })
	st, err := stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	review, err := s.Review(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Push(context.Background(), st, review.Token, "from a process that is killed")
	if err := os.WriteFile(os.Getenv("BRINE_TEST_PUSH_READY"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

func TestAKilledPushBlocksNothing(t *testing.T) {
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []struct {
		name, git string
		arrived   bool
	}{
		// Killed while Git was asked to push, before it sent anything.
		{"between commit and push", "case \" $* \" in *\" push \"*) : >\"$BRINE_TEST_PUSH_READY\"; exec sleep 60;; esac\n", false},
		// Killed once the remote had it, before any stack moved.
		{"between push and advance", "", true},
	} {
		t.Run(at.name, func(t *testing.T) {
			r := newChangeRig(t)
			r.write("compose.pkl", recipe+"// mine\n")
			work := t.TempDir()
			bin, ready := filepath.Join(work, "git"), filepath.Join(work, "ready")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+at.git+"exec '"+real+"' \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestPushAndStop$")
			cmd.Env = append(os.Environ(), "BRINE_TEST_PUSH_DATA="+r.data, "BRINE_TEST_PUSH_GIT="+bin, "BRINE_TEST_PUSH_READY="+ready)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the push never got there")
				}
			}
			// Brine and its Git at once: it must not see its Git die.
			_ = cmd.Process.Signal(syscall.SIGSTOP)
			_ = exec.Command("pkill", "-KILL", "-P", strconv.Itoa(cmd.Process.Pid)).Run()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			if c := r.change(); c.Sent == "" {
				t.Fatalf("the push left no trace: %+v", c)
			}
			before := r.inBare("rev-parse", "main")
			moved := r.sync(r.id)
			if r.inBare("rev-parse", "main") != before {
				t.Fatal("it was pushed again")
			}
			if at.arrived {
				r.none()
				if !slices.Equal(moved, []string{"web"}) || r.read("web", "compose.pkl") != recipe+"// mine\n" {
					t.Fatalf("moved %v", moved)
				}
			} else if c := r.change(); !c.Lost || len(moved) != 0 {
				t.Fatalf("%+v %v", c, moved)
			}
			r.others(map[string]string{"db/compose.pkl": recipe + "// theirs\n"})
			if moved := r.sync(r.id); !slices.Equal(moved, []string{"db"}) {
				t.Fatalf("later fetches: %v", moved)
			}
		})
	}
}

// A stack made again under the name of a deleted one starts without a change.
func TestAChangeDoesNotOutliveItsStack(t *testing.T) {
	r := newChangeRig(t)
	r.write("compose.pkl", "mine")
	if err := r.stacks.Delete("web"); err != nil {
		t.Fatal(err)
	}
	// An ID of its own, as every new stack has.
	r.stacks.SetNewID(func(string) store.StackID { return "again" })
	made, err := r.s.Add(context.Background(), r.id, "web", "web", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Change(made); !errors.Is(err, ErrNoChange) {
		t.Fatalf("a change is still pending: %v", err)
	}
}

// A change is kept by the stack's ID, whatever the stacks are named.
func TestAChangeIsKeptByTheStacksID(t *testing.T) {
	r := newChangeRig(t)
	of := func(id store.StackID, name string) *store.Stack {
		return &store.Stack{ID: id, Name: name, Git: &store.GitSource{Repository: r.id}}
	}
	a, b := of("b", "a"), of("a", "b")
	for _, st := range []*store.Stack{a, b} {
		if err := r.s.saveChange(st, Change{Files: map[string]ChangedFile{"x.pkl": {Text: st.Name}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.s.Discard(a); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Change(a); !errors.Is(err, ErrNoChange) {
		t.Fatal(err)
	}
	if c, err := r.s.Change(b); err != nil || c.Files["x.pkl"].Text != "b" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestAChangeOfPlainFilesInFolders(t *testing.T) {
	r := newChangeRig(t)
	r.others(map[string]string{"web/prometheus.yml": "scrape: 1\n", "web/rules/disk.yml": "disk: 80\n", "web/rules/load.yml": "load: 1\n"})
	r.sync(r.id)
	r.write("prometheus.yml", "scrape: 2\n")
	r.write("alerts/new/cpu.yml", "cpu: 90\n")
	if err := r.s.DeleteFile(context.Background(), r.stack("web"), "rules/disk.yml", "alice"); err != nil {
		t.Fatal(err)
	}
	r.write("rules/load.yml", "load: 2\n")
	r.others(map[string]string{"web/rules/load.yml": "load: 3\n"})
	head := r.inBare("rev-parse", "main")
	review, err := r.s.Review(context.Background(), r.stack("web"))
	if err != nil || !review.Conflict() {
		t.Fatal("no conflict", err)
	}
	if err := r.s.Push(context.Background(), r.stack("web"), review.Token, ""); !errors.Is(err, gitpkg.ErrConflict) || r.inBare("rev-parse", "main") != head {
		t.Fatal(err)
	}
	if err := r.s.Keep(context.Background(), r.stack("web"), review.Token); err != nil {
		t.Fatal(err)
	}
	if err := r.push(); err != nil {
		t.Fatal(err)
	}
	want := "A\tweb/alerts/new/cpu.yml\nM\tweb/prometheus.yml\nD\tweb/rules/disk.yml\nM\tweb/rules/load.yml"
	if got := r.inBare("diff-tree", "-r", "--name-status", "--no-commit-id", "main"); got != want {
		t.Errorf("the commit has %q", got)
	}
}
