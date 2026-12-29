//go:build linux || darwin

package stacklock

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func deadline() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 2*time.Second)
}

func acquireIn(ctx context.Context, path string, key [32]byte) (*Lock, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return AcquireAt(ctx, dir, key)
}

func TestAcquire(t *testing.T) {
	dir := t.TempDir()
	var a, b [32]byte
	b[0] = 1
	ctx, cancel := deadline()
	defer cancel()
	first, err := acquireIn(ctx, dir, a)
	if err != nil {
		t.Fatal(err)
	}
	other, err := acquireIn(ctx, dir, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Release(); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer stop()
	if _, err := acquireIn(short, dir, a); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	cancelled, stopNow := context.WithCancel(ctx)
	stopNow()
	if _, err := acquireIn(cancelled, dir, a); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	again, err := acquireIn(ctx, dir, a)
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireIn(context.Background(), dir, a); err == nil {
		t.Fatal("accepted unbounded wait")
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := deadline()
	defer cancel()
	first, err := acquireIn(ctx, dir, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	waiting, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		l, err := acquireIn(waiting, dir, [32]byte{})
		if l != nil {
			l.Release()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("waiter returned before cancellation: %v", err)
	case <-time.After(80 * time.Millisecond):
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not unblock waiter")
	}
}

func TestRejectFIFO(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "0000000000000000000000000000000000000000000000000000000000000000.lock")
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := deadline()
	defer cancel()
	if l, err := acquireIn(ctx, dir, [32]byte{}); err == nil {
		l.Release()
		t.Fatal("accepted FIFO")
	}
}

func TestRejectSymlink(t *testing.T) {
	dir := t.TempDir()
	var key [32]byte
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "0000000000000000000000000000000000000000000000000000000000000000.lock")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := deadline()
	defer cancel()
	if _, err := acquireIn(ctx, dir, key); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestProcessDeathReleasesLock(t *testing.T) {
	if os.Getenv("DILL_LOCK_CHILD") == "1" {
		ctx, cancel := deadline()
		defer cancel()
		l, err := acquireIn(ctx, os.Getenv("DILL_LOCK_DIR"), [32]byte{})
		if err != nil {
			os.Exit(2)
		}
		_ = l
		os.Stdout.WriteString("locked\n")
		for {
			time.Sleep(time.Hour)
		}
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessDeathReleasesLock$")
	cmd.Env = append(os.Environ(), "DILL_LOCK_CHILD=1", "DILL_LOCK_DIR="+dir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	ready := make(chan error, 1)
	go func() {
		b := make([]byte, 7)
		_, err := io.ReadFull(stdout, b)
		if err == nil && string(b) != "locked\n" {
			err = errors.New("unexpected child output")
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child did not lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	_, err = acquireIn(ctx, dir, [32]byte{})
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("active child lock: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	ctx, cancel = deadline()
	defer cancel()
	l, err := acquireIn(ctx, dir, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
}

// A lock file removed between opening and locking it is opened anew.
func TestAcquireAfterRemoval(t *testing.T) {
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	key := [32]byte{1}
	opened := 0
	lock, err := acquire(context.Background(), func(name string) (int, error) {
		opened++
		fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC, 0600)
		if opened == 1 && err == nil {
			err = RemoveAt(dir, key)
		}
		return fd, err
	}, key, unix.LOCK_EX, false)
	if err != nil || opened != 2 || !ExistsAt(dir, key) {
		t.Fatalf("opened %d times: %v", opened, err)
	}
	if _, err := TryAcquireAt(dir, key); !errors.Is(err, ErrBusy) {
		t.Fatalf("the lock is not the one at the path: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
}

// On macOS one of several that create the file at once is told that it is not
// there. Each still has to get the lock.
func TestAcquireByManyOnFirstUse(t *testing.T) {
	path := t.TempDir()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for round := range 200 {
		key := [32]byte{byte(round)}
		for range 12 {
			wg.Go(func() {
				lock, err := AcquireSharedAt(ctx, dir, key)
				if err != nil {
					t.Error(err)
					return
				}
				lock.Release()
			})
		}
		wg.Wait()
	}
	if err := os.Remove(path); err == nil {
		t.Fatal("the folder was empty")
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireAt(ctx, dir, [32]byte{}); !errors.Is(err, unix.ENOENT) {
		t.Fatal("a lock in a folder that is gone:", err)
	}
}
