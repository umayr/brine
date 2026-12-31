package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/umayr/brine/internal/git"
)

// pushChild is what the Brine that TestPushKilled kills is told to do.
type pushChild struct {
	Data, Git, Body string
	Command         Command
	At              string // "save" or "end" kills from within, "" leaves it to Git
}

// pushAndDie takes one push as Brine does, with the stack's files in a folder
// that stands for the stack's.
func pushAndDie(told string) error {
	var c pushChild
	if err := json.Unmarshal([]byte(told), &c); err != nil {
		return err
	}
	ctx := context.Background()
	h := Open(ctx, c.Data, nil, &git.Runner{Binary: c.Git})
	body, err := os.Open(c.Body)
	if err != nil {
		return err
	}
	in, err := h.Receive(ctx, web, "", c.Command, body)
	if err != nil {
		return err
	}
	defer in.Close()
	die := func(at string) {
		if c.At == at {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	_, err = h.Take(ctx, web, in, "ana", func(files map[string]File) (func() error, error) {
		err := os.WriteFile(filepath.Join(c.Data, "saved"), files["compose.pkl"].Content, 0o600)
		die("save")
		return func() error { return nil }, err
	})
	die("end")
	return err
}

// pushOf makes a commit on top of what the history holds, as a clone would, and
// returns the body of the push of it.
func pushOf(t *testing.T, data, content string) (Command, []byte) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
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
	run("", "clone", "--quiet", repositories(t, data)[0], clone)
	old := strings.TrimSpace(string(run("", "-C", clone, "rev-parse", "HEAD")))
	if err := os.WriteFile(filepath.Join(clone, "compose.pkl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	run("", "-C", clone, "commit", "--quiet", "-am", "edit")
	command := Command{old, strings.TrimSpace(string(run("", "-C", clone, "rev-parse", "HEAD"))), branch}
	line := command.Old + " " + command.New + " " + branch + "\x00 report-status side-band-64k\n"
	body := append([]byte(pktLine(line)+"0000"), run(command.New+"\n^"+command.Old+"\n", "-C", clone, "pack-objects", "--stdout", "--revs", "--quiet")...)
	return command, body
}

func mainOf(t *testing.T, data string) string {
	t.Helper()
	ref, err := os.ReadFile(filepath.Join(repositories(t, data)[0], branch))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ref))
}

// Brine is killed between each two steps of taking a push. A version counts only
// once its line is written; before that, main is put back to the one before, and
// what is saved after counts as if there had been no push.
func TestPushKilled(t *testing.T) {
	t.Parallel()
	for _, at := range []struct {
		name, git, when, within string
		counts                  bool
	}{
		{name: "before Git takes it", git: "receive-pack", when: "before"},
		{name: "after Git takes it", git: "receive-pack", when: "after"},
		{name: "before its objects are taken over", git: "pack-objects", when: "before"},
		{name: "before the files are saved", git: "pack-objects", when: "after"},
		{name: "while the files are saved", within: "save"},
		{name: "before main moves", git: "update-ref refs/heads/main NEW", when: "before"},
		{name: "before the version's line", git: "update-ref refs/heads/main NEW", when: "after"},
		{name: "before the client is told", within: "end", counts: true},
	} {
		t.Run(at.name, func(t *testing.T) {
			t.Parallel()
			data := t.TempDir()
			keep(t, open(t, data), web, text("one"))
			command, body := pushOf(t, data, "two")
			scratch := t.TempDir()
			child := pushChild{Data: data, Git: "git", Body: filepath.Join(scratch, "body"), Command: command, At: at.within}
			if err := os.WriteFile(child.Body, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if at.git != "" {
				// It goes on a while: one that ends at once can be seen to have ended
				// by a Brine that is not quite dead, which would go on to the next
				// step.
				kill := "kill -9 $PPID; exec sleep 1"
				if at.when == "after" {
					kill = `git "$@"; ` + kill
				}
				child.Git = filepath.Join(scratch, "git")
				script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *%q*) %s;; esac\nexec git \"$@\"\n", strings.Replace(at.git, "NEW", command.New, 1), kill)
				if err := os.WriteFile(child.Git, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			told, err := json.Marshal(child)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), "HISTORY_TEST_PUSH="+string(told))
			said, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != -1 {
				t.Fatalf("Brine was not killed: %v\n%s", err, said)
			}

			h := open(t, data)
			if left, err := filepath.Glob(filepath.Join(data, "history", incomingPrefix+"*")); err != nil || len(left) > 0 {
				t.Fatalf("left behind: %v %v", left, err)
			}
			want, commit, held := []int{1}, command.Old, "one"
			if at.counts {
				want, commit, held = []int{2, 1}, command.New, "two"
			}
			if got := numbers(t, h, web); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("versions %v, want %v", got, want)
			}
			if got := mainOf(t, data); got != commit {
				t.Fatalf("main is at %s, want %s", got, commit)
			}
			if _, files, err := h.Read(t.Context(), web, want[0]); err != nil || string(files["compose.pkl"].Content) != held {
				t.Fatalf("version %d: %v %q", want[0], err, files["compose.pkl"].Content)
			}
			if v := keep(t, h, web, text("three")); v.Number != want[0]+1 {
				t.Fatalf("%+v", v)
			}
		})
	}
}

// A push that is received and not taken leaves the history as it was.
func TestPushNotTaken(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	command, body := pushOf(t, data, "two")
	before := snapshot(t, filepath.Join(data, "history"))
	receive := func() *Incoming {
		t.Helper()
		in, err := h.Receive(t.Context(), web, "", command, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return in
	}

	in := receive()
	refused := errors.New("refused")
	_, err := h.Take(t.Context(), web, in, "ana", func(map[string]File) (func() error, error) { return nil, refused })
	if !errors.Is(err, refused) || mainOf(t, data) != command.Old || fmt.Sprint(numbers(t, h, web)) != "[1]" {
		t.Fatal(err, numbers(t, h, web))
	}
	in.Close()

	// A line that cannot be written takes the save back.
	in = receive()
	records := filepath.Join(repositories(t, data)[0], recordsFile)
	if err := os.Chmod(records, 0o400); err != nil {
		t.Fatal(err)
	}
	undone := false
	_, err = h.Take(t.Context(), web, in, "ana", func(map[string]File) (func() error, error) { return func() error { undone = true; return nil }, nil })
	if os.Getuid() != 0 && (err == nil || !undone || mainOf(t, data) != command.Old) {
		t.Fatal(err, undone, mainOf(t, data))
	}
	in.Close()
	if err := os.Chmod(records, 0o600); err != nil {
		t.Fatal(err)
	}

	// Someone else saved in between.
	in = receive()
	keep(t, h, web, text("other"))
	_, err = h.Take(t.Context(), web, in, "ana", func(map[string]File) (func() error, error) {
		t.Fatal("saved over a newer version")
		return nil, nil
	})
	if !errors.Is(err, ErrBehind) {
		t.Fatal(err)
	}
	in.Close()
	if _, err := h.Receive(t.Context(), web, "", command, io.LimitReader(bytes.NewReader(body), int64(len(body)))); !errors.Is(err, ErrBehind) {
		t.Fatal(err)
	}
	if left, err := filepath.Glob(filepath.Join(data, "history", incomingPrefix+"*")); err != nil || len(left) > 0 {
		t.Fatalf("left behind: %v %v", left, err)
	}
	if len(snapshot(t, filepath.Join(data, "history"))) <= len(before) {
		t.Fatal("the save in between is not there")
	}
}

// What a crash leaves past the last version is taken back by the next one that
// holds the history alone.
func TestSettles(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	dir := repositories(t, data)[0]
	records := filepath.Join(dir, recordsFile)
	whole, err := os.ReadFile(records)
	if err != nil {
		t.Fatal(err)
	}
	keep(t, h, web, text("two"))
	two := mainOf(t, data)

	// main moved, and only half of the line is there.
	both, err := os.ReadFile(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(records, both[:len(whole)+20], 0o600); err != nil {
		t.Fatal(err)
	}
	h = open(t, data)
	if got, err := os.ReadFile(records); err != nil || !bytes.Equal(got, whole) || mainOf(t, data) == two {
		t.Fatalf("%v: %s, main %s", err, got, mainOf(t, data))
	}
	if got := numbers(t, h, web); fmt.Sprint(got) != "[1]" {
		t.Fatal(got)
	}
	if v := keep(t, h, web, text("three")); v.Number != 2 {
		t.Fatalf("%+v", v)
	}
}
