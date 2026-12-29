//go:build linux || darwin

package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// behind is a checkout one commit behind its remote.
func behind(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	origin := repo(t)
	clone := filepath.Join(t.TempDir(), "clone")
	gitCmd(t, origin, "clone", "--quiet", "--depth", "1", "file://"+origin, clone)
	if err := os.WriteFile(filepath.Join(origin, "file"), []byte("next"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, origin, "commit", "--quiet", "-am", "next")
	return clone
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// A pull stopped while Git writes leaves index.lock. The next pull knows that
// Git is gone and removes it.
func TestPullRemovesTheLockItsStoppedGitLeft(t *testing.T) {
	clone := behind(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "git")
	pipe, writing := signal(t)
	script := "#!/bin/sh\ncase \" $* \" in *\" merge \"*) : >.git/index.lock; exec 3>'" + pipe + "'; sleep 600;; *) exec " + quote(real) + " \"$@\";; esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// The pull is stopped once Git holds the lock, however long that takes.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&Runner{Binary: bin}).Pull(ctx, clone)
		done <- err
	}()
	select {
	case r := <-writing:
		defer r.Close()
	case err := <-done:
		t.Fatalf("the pull ended before it wrote: %v", err)
	case <-time.After(stuck):
		t.Fatal("the pull never wrote")
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("the stopped pull succeeded")
	}
	lock := filepath.Join(clone, ".git", "index.lock")
	if !exists(lock) {
		t.Fatal("the stopped pull left no lock to recover from")
	}
	changed, err := New().Pull(context.Background(), clone)
	if err != nil || !changed || exists(lock) {
		t.Fatalf("changed=%v err=%v lock left=%v", changed, err, exists(lock))
	}
}

// A lock that may not be from a Git process of Brine that is gone stays, and the
// refusal names it.
func TestPullKeepsALockItCannotBeSureOf(t *testing.T) {
	clone := behind(t)
	lock := filepath.Join(clone, ".git", "index.lock")
	marker := filepath.Join(clone, ".git", "brine.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Brine's Git was not writing: the lock is someone else's.
	_, err := New().Pull(context.Background(), clone)
	if err == nil || !strings.Contains(err.Error(), lock) || !exists(lock) {
		t.Fatalf("err=%v lock kept=%v", err, exists(lock))
	}
	// A Git process Brine started still holds the marker.
	held, err := os.OpenFile(marker, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := held.WriteString("writing\n"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err := New().Pull(context.Background(), clone); err == nil || !exists(lock) {
		t.Fatalf("a running Git's lock was taken: err=%v lock kept=%v", err, exists(lock))
	}
	// Once it is gone, as after Brine restarts, the lock is a leftover.
	held.Close()
	if changed, err := New().Pull(context.Background(), clone); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
}

// A program that Brine just started holds a copy of the lock until it runs: the
// next command waits for that, and does not say that Git still runs.
func TestHoldWaitsForALockThatWasJustLetGo(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	copied, err := os.Create(filepath.Join(repo, ".git", marker))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(copied.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { copied.Close() })
	_, release, err := holdCheckout(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	release()
}
