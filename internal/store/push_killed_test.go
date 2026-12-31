//go:build linux || darwin

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// TestMain is also the Brine that TestKilledWhileAPushChangesFiles kills.
func TestMain(m *testing.M) {
	if told := os.Getenv("STORE_TEST_PUSH"); told != "" {
		fmt.Println(savePushAndDie(told))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type killedPush struct {
	Data, Body string
	Command    history.Command
	Step       int // of the save, at which it is killed
}

// savePushAndDie takes a push with the parts Brine takes it with, the stack's
// files and its history, and kills itself at a step of the save.
func savePushAndDie(told string) error {
	var c killedPush
	if err := json.Unmarshal([]byte(told), &c); err != nil {
		return err
	}
	ctx := context.Background()
	stacks, err := store.NewFSStore(c.Data)
	if err != nil {
		return err
	}
	h := history.Open(ctx, c.Data, stacks, git.New())
	stack, err := stacks.Get("web")
	if err != nil {
		return err
	}
	body, err := os.Open(c.Body)
	if err != nil {
		return err
	}
	in, err := h.Receive(ctx, stack, "", c.Command, body)
	if err != nil {
		return err
	}
	defer in.Close()
	_, err = h.Take(ctx, stack, in, "ana", func(files map[string]history.File) (func() error, error) {
		text := map[string]string{}
		for name, file := range files {
			text[name] = string(file.Content)
		}
		step := 0
		store.AtEachStep(stacks, func() {
			if step++; step == c.Step {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		})
		return func() error { return nil }, stacks.ReplaceFiles("web", "compose.pkl", text)
	})
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

// A push deletes one file and adds another, and Brine is killed at each step of
// saving that. The version before always has the old files. What the stack holds
// after is one of those listed: the deletions come first, so it can be neither
// the old files nor the new ones, which the next save or clone keeps as it is.
// And ReplaceFiles is not one step for a plain file and its record: in two
// places nothing can be kept until a person deletes, or adds again, the file that
// is named.
func TestKilledWhileAPushChangesFiles(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for _, c := range []struct {
		name, gone, made string
		// states are what is found, in the order of the steps.
		states []string
	}{
		{name: "files", gone: "old.conf", made: "new.conf", states: []string{
			"old",
			"cannot be kept: old.conf is recorded as a file of this stack but is missing",
			"neither: compose.pkl",
			"cannot be kept: new.conf is recorded as a file of this stack but is missing",
			"new",
		}},
		{name: "files in a folder", gone: "conf/old.conf", made: "conf/new.conf", states: []string{
			"old",
			"cannot be kept: conf/old.conf is recorded as a file of this stack but cannot be read",
			"neither: compose.pkl",
			"cannot be kept: conf/new.conf is recorded as a file of this stack but cannot be read",
			"new",
		}},
		{name: "modules", gone: "old.pkl", made: "new.pkl", states: []string{"old", "neither: compose.pkl", "new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var states []string
			for step := 1; ; step++ {
				state, killed := killAt(t, step, c.gone, c.made)
				if !killed {
					if state != "new" {
						t.Fatal("not killed:", state)
					}
					break
				}
				t.Logf("step %d: %s", step, state)
				if len(states) == 0 || states[len(states)-1] != state {
					states = append(states, state)
				}
				if step > 100 {
					t.Fatal("no end")
				}
			}
			if !slices.Equal(states, c.states) {
				t.Fatalf("found %q", states)
			}
		})
	}
}

// killAt saves a push that deletes gone and adds made, kills it at step, and
// says what the stack holds then.
func killAt(t *testing.T, step int, gone, made string) (state string, killed bool) {
	t.Helper()
	data := t.TempDir()
	stacks, err := testutil.NewFSStore(data)
	testutil.OK(t, err)
	old := map[string]string{"compose.pkl": "// recipe\n", gone: "old\n"}
	_, err = stacks.CreateFiles("", "web", "compose.pkl", map[string]string{"compose.pkl": old["compose.pkl"]})
	testutil.OK(t, err)
	// A module in a folder is not made through the store, so the files are put as
	// a whole.
	testutil.OK(t, stacks.ReplaceFiles("web", "compose.pkl", old))
	next := map[string]string{"compose.pkl": old["compose.pkl"], made: "new\n"}
	stack, err := stacks.Get("web")
	testutil.OK(t, err)
	h := history.Open(t.Context(), data, stacks, git.New())
	_, err = h.KeepNow(t.Context(), stack, history.Version{How: history.Browser})
	testutil.OK(t, err)

	scratch := t.TempDir()
	c := killedPush{Data: data, Body: filepath.Join(scratch, "body"), Step: step}
	var body []byte
	c.Command, body = pushOf(t, data, filepath.Join(scratch, "clone"), gone, made)
	testutil.OK(t, os.WriteFile(c.Body, body, 0o600))
	told, err := json.Marshal(c)
	testutil.OK(t, err)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "STORE_TEST_PUSH="+string(told))
	said, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() == -1:
		killed = true
	default:
		t.Fatalf("step %d: %v\n%s", step, err, said)
	}

	stacks, err = testutil.NewFSStore(data)
	testutil.OK(t, err)
	h = history.Open(t.Context(), data, stacks, git.New())
	stack, err = stacks.Get("web")
	testutil.OK(t, err)
	versionOne := func() {
		t.Helper()
		_, files, err := h.Read(t.Context(), stack, 1)
		if err != nil || string(files[gone].Content) != "old\n" {
			t.Fatalf("step %d: the version before: %v %v", step, files, err)
		}
	}
	versionOne()

	source, err := stacks.Source("web")
	switch {
	case err != nil:
		state = "cannot be kept: " + err.Error()
		if _, err := h.KeepNow(t.Context(), stack, history.Version{How: history.Outside}); err == nil {
			t.Fatalf("step %d: kept", step)
		}
		// A person deletes the file that was to go, or adds the new one again, and
		// the files can be kept once more.
		if name, _, _ := strings.Cut(err.Error(), " "); name == gone {
			testutil.OK(t, stacks.DeleteFile("web", name))
		} else {
			testutil.OK(t, stacks.WriteFile("web", name, ""))
		}
		source, err = stacks.Source("web")
		testutil.OK(t, err)
	case maps.Equal(source, old):
		state = "old"
	case maps.Equal(source, next):
		state = "new"
	default:
		state = "neither: " + strings.Join(slices.Sorted(maps.Keys(source)), " ")
	}
	// Whatever is there, the next save or clone keeps it, unless the history has it
	// already.
	v, err := h.KeepNow(t.Context(), stack, history.Version{How: history.Outside})
	testutil.OK(t, err)
	_, files, err := h.Read(t.Context(), stack, v.Number)
	testutil.OK(t, err)
	if len(files) != len(source) {
		t.Fatalf("step %d: kept %v of %v", step, files, source)
	}
	for name, text := range source {
		if string(files[name].Content) != text {
			t.Fatalf("step %d: %s is kept as %q", step, name, files[name].Content)
		}
	}
	versionOne()
	// Nothing is left in the folder that the stack does not list.
	for _, name := range []string{gone, made} {
		if _, err := os.Lstat(filepath.Join(data, "stacks", "web", name)); err == nil {
			if _, listed := source[name]; !listed {
				state += ", and " + name + " is in the folder but is not the stack's"
			}
		}
	}
	return state, killed
}

// pushOf is a push, on top of what the history of web holds, that deletes gone
// and adds made.
func pushOf(t *testing.T, data, clone, gone, made string) (history.Command, []byte) {
	t.Helper()
	run := func(in string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"}
		cmd.Stdin = strings.NewReader(in)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	repositories, err := filepath.Glob(filepath.Join(data, "history", "web-*", "1"))
	testutil.OK(t, err)
	run("", "clone", "--quiet", repositories[0], clone)
	old := strings.TrimSpace(string(run("", "-C", clone, "rev-parse", "HEAD")))
	run("", "-C", clone, "rm", "--quiet", gone)
	testutil.Write(t, filepath.Join(clone, made), "new\n")
	run("", "-C", clone, "add", "--all")
	run("", "-C", clone, "commit", "--quiet", "-m", "change")
	command := history.Command{Old: old, New: strings.TrimSpace(string(run("", "-C", clone, "rev-parse", "HEAD"))), Ref: "refs/heads/main"}
	line := command.Old + " " + command.New + " " + command.Ref + "\x00 report-status side-band-64k\n"
	body := append([]byte(fmt.Sprintf("%04x%s0000", len(line)+4, line)),
		run(command.New+"\n^"+command.Old+"\n", "-C", clone, "pack-objects", "--stdout", "--revs", "--quiet")...)
	return command, body
}
