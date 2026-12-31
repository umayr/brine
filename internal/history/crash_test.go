package history

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/git"
)

// TestMain is also the Brine that TestKilled kills: it saves without end, says
// each number once it is kept, and clears the history now and then. And it is
// the one that TestPushKilled kills.
func TestMain(m *testing.M) {
	if push := os.Getenv("HISTORY_TEST_PUSH"); push != "" {
		fmt.Println(pushAndDie(push))
		os.Exit(1)
	}
	data := os.Getenv("HISTORY_TEST_SAVES")
	if data == "" {
		os.Exit(m.Run())
	}
	h := Open(context.Background(), data, nil, git.New())
	fmt.Println("open")
	var err error
	for n := 1; err == nil; n++ {
		var v Version
		if v, err = h.Keep(context.Background(), web, Version{Entrypoint: "compose.pkl"}, text(fmt.Sprint(os.Getpid(), n))); err == nil {
			fmt.Println("kept", v.Number)
		}
		if err == nil && n%7 == 0 {
			fmt.Println("clearing", v.Number)
			err = h.Clear(context.Background(), web)
		}
	}
	fmt.Println(err)
	os.Exit(1)
}

// Brine is killed again and again while it saves and clears. No version it said
// was kept is lost, except to clearing, and the next one is always kept.
func TestKilled(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	const rounds = 40
	total, read := 0, 0 // read is the newest version that an earlier round has read
	for round := range rounds {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "HISTORY_TEST_SAVES="+data)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Killed in the middle of the first save, or of one after up to eight:
		// counted in what it says, as a time says nothing on a busy machine.
		after, wait := round%9, time.Duration(rand.IntN(20))*time.Millisecond
		// Only so that a Brine that says nothing does not hold the test.
		stuck := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
		kept, cleared, saved, killing := 0, 0, 0, false
		for lines := bufio.NewScanner(out); lines.Scan(); {
			if _, err := fmt.Sscanf(lines.Text(), "kept %d", &kept); err == nil {
				saved++
				total++
			} else if _, err := fmt.Sscanf(lines.Text(), "clearing %d", &cleared); err != nil && lines.Text() != "open" {
				t.Fatalf("round %d: %s", round, lines.Text())
			}
			if !killing && saved >= after {
				killing = true
				time.AfterFunc(wait, func() { _ = cmd.Process.Kill() })
			}
		}
		if !stuck.Stop() || saved < after {
			t.Fatalf("round %d: Brine ended after %d saves, before it was killed", round, saved)
		}
		_ = cmd.Wait()

		h := open(t, data)
		if dirs := repositories(t, data); len(dirs) > 1 {
			t.Fatalf("left behind: %v", dirs)
		}
		list, err := h.List(t.Context(), web, 0, 10000)
		if err != nil || len(list) > 0 && list[0].Number < kept || len(list) == 0 && kept > 0 {
			t.Fatalf("round %d, %s after save %d: version %d was kept, and there is %+v: %v", round, wait, after, kept, list, err)
		}
		for i, v := range list {
			if v.Number != list[0].Number-i {
				t.Fatalf("round %d: %+v", round, list)
			}
			// The last round reads those of every round again, as they were left.
			if v.Number <= read && i < len(list)-1 && round < rounds-1 {
				continue
			}
			if _, _, err := h.Read(t.Context(), web, v.Number); err != nil {
				t.Fatalf("round %d, version %d: %v", round, v.Number, err)
			}
		}
		if len(list) > 0 {
			read = list[0].Number
		}
		if len(list) > 0 && kept > 0 && list[len(list)-1].Number > max(cleared, 1) && cleared > 0 {
			t.Fatalf("round %d: cleared at %d, and the oldest is %d", round, cleared, list[len(list)-1].Number)
		}
		if v := keep(t, h, web, text(fmt.Sprint("after ", round))); len(list) > 0 && v.Number != list[0].Number+1 {
			t.Fatalf("round %d: %+v after %+v", round, v, list[0])
		}
	}
	if total < 40 {
		t.Fatalf("only %d versions were kept, so little was tested", total)
	}
}

// A Git that gets only the start of a version, as when Brine ends, adds nothing.
func TestCutShort(t *testing.T) {
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	cut := filepath.Join(t.TempDir(), "git")
	for bytes := 0; bytes < 700; bytes += 9 {
		script := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *fast-import*) head -c %d | git \"$@\";; *) exec git \"$@\";; esac\n", bytes)
		if err := os.WriteFile(cut, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		broken := Open(t.Context(), data, nil, &git.Runner{Binary: cut})
		// A version has a commit, two files and "done": more than 250 bytes.
		_, err := broken.Keep(t.Context(), web, Version{Entrypoint: "compose.pkl"}, text("two"))
		if err == nil {
			if bytes < 250 {
				t.Fatalf("kept from %d bytes", bytes)
			}
			break
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatal(err)
		}
		if got := numbers(t, h, web); len(got) != 1 {
			t.Fatalf("after %d bytes: %v", bytes, got)
		}
	}
	keep(t, h, web, text("two"))
	reads(t, h, web, 1, text("one"))
	reads(t, h, web, 2, text("two"))
}

func TestLeftoverLocks(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	dir := repositories(t, data)[0]
	left := []string{"HEAD.lock", "packed-refs.lock", "config.lock", "refs/heads/main.lock", "fast_import_crash_1", "objects/pack/tmp_pack_x", "objects/pack/.tmp-1-pack-x.pack", "objects/pack/pack-x.keep"}
	for _, name := range left {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if v := keep(t, h, web, text("two")); v.Number != 2 {
		t.Fatalf("%+v", v)
	}
	for _, name := range left {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A Git that outlived its Brine has the lock until it ends, and is waited for.
func TestWaitsForTheLock(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	h := open(t, data)
	keep(t, h, web, text("one"))
	lock, err := os.Open(filepath.Join(filepath.Dir(repositories(t, data)[0]), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	sleeper := exec.Command("sleep", "0.3")
	sleeper.ExtraFiles = []*os.File{lock}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := h.List(ctx, web, 0, 1); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnreadable) {
		t.Fatal(err)
	}
	if v := keep(t, h, web, text("two")); v.Number != 2 {
		t.Fatalf("%+v", v)
	}
	if err := sleeper.Wait(); err != nil {
		t.Fatal(err)
	}
}
