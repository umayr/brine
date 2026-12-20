package main

import (
	"bufio"
	"context"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/secretbindings"
)

// A second Brine on the same data folder refuses at once and names the first,
// which keeps its lock.
func TestInstanceLockRefusesASecondBrine(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	first, err := lockInstance(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("data folder %v %v", info, err)
	}
	want := "the data folder is in use by another Brine (pid " + strconv.Itoa(os.Getpid()) + ")"
	if _, err := lockInstance(dir, true); err == nil || err.Error() != want {
		t.Fatalf("second: %v", err)
	}
	if _, err := lockInstance(dir, true); err == nil {
		t.Fatal("the first lost its lock")
	}
	first.Close()
	again, err := lockInstance(dir, true)
	if err != nil {
		t.Fatalf("after the first stopped: %v", err)
	}
	again.Close()
}

// A link or folder in place of the lock file is refused, not followed.
func TestInstanceLockNeedsARegularFile(t *testing.T) {
	for name, create := range map[string]func(string) error{
		"link":   func(p string) error { return os.Symlink(filepath.Join(filepath.Dir(p), "elsewhere"), p) },
		"folder": func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		dir := t.TempDir()
		if err := create(filepath.Join(dir, instanceLockName)); err != nil {
			t.Fatal(err)
		}
		if f, err := lockInstance(dir, true); err == nil {
			f.Close()
			t.Fatalf("%s: locked", name)
		}
	}
}

// A Brine that crashes leaves no stale lock: the kernel releases it.
func TestInstanceLockIsReleasedWhenItsHolderDies(t *testing.T) {
	if dir := os.Getenv("BRINE_TEST_INSTANCE_LOCK_DIR"); dir != "" {
		if _, err := lockInstance(dir, true); err != nil {
			os.Exit(2)
		}
		os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInstanceLockIsReleasedWhenItsHolderDies$", "-test.count=1")
	child.Env = append(os.Environ(), "BRINE_TEST_INSTANCE_LOCK_DIR="+dir)
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "locked\n" {
		child.Process.Kill()
		t.Fatalf("child: %q %v", line, err)
	}
	want := "(pid " + strconv.Itoa(child.Process.Pid) + ")"
	if _, err := lockInstance(dir, true); err == nil || !strings.HasSuffix(err.Error(), want) {
		child.Process.Kill()
		t.Fatalf("while the child holds it: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.Wait()
	f, err := lockInstance(dir, true)
	if err != nil {
		t.Fatalf("after the holder died: %v", err)
	}
	f.Close()
}

// brine itself refuses before it reads or changes anything in the folder.
func TestBrineRefusesADataFolderInUse(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	held, err := lockInstance(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	binary := filepath.Join(t.TempDir(), "brine")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	out, err := exec.CommandContext(ctx, binary, "--data-dir", dir, "--port", "0").CombinedOutput()
	want := "the data folder is in use by another Brine (pid " + strconv.Itoa(os.Getpid()) + ")"
	if err == nil || !strings.Contains(string(out), want) {
		t.Fatalf("%v %s", err, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != instanceLockName {
		t.Fatalf("the refused Brine touched the folder: %v %v", entries, err)
	}
}

// The offline commands refuse while a Brine holds the data folder.
func TestOfflineCommandsRefuseADataFolderInUse(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := lockInstance(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	want := "the data folder is in use by another Brine (pid " + strconv.Itoa(os.Getpid()) + ")"

	t.Run("reset owner password", func(t *testing.T) {
		fs := flag.NewFlagSet("brine", flag.ContinueOnError)
		fs.String("data-dir", "", "")
		fs.Bool("reset-owner-password", false, "")
		if err := fs.Parse([]string{"--data-dir", dir, "--reset-owner-password"}); err != nil {
			t.Fatal(err)
		}
		input := filepath.Join(t.TempDir(), "password")
		if err := os.WriteFile(input, []byte("synthetic-new-password-0123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(input)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := resetOwnerPassword(fs, dir, "", f); err == nil || err.Error() != want {
			t.Fatalf("reset: %v", err)
		}
	})

	t.Run("process quarantine recover", func(t *testing.T) {
		q, err := secretbindings.NewQuarantine(dir)
		if err != nil {
			t.Fatal(err)
		}
		id := secretbindings.DeploymentID("synthetic")
		token, err := q.Begin(id)
		if err != nil {
			t.Fatal(err)
		}
		fs := flag.NewFlagSet("brine", flag.ContinueOnError)
		root := dir
		act := registerQuarantineFlags(fs, &root, io.Discard, func(d string) (io.Closer, error) { return lockInstance(d, false) })
		if err := fs.Parse([]string{"--process-quarantine=recover", "--quarantine-stack=synthetic", "--quarantine-token=" + token, "--quarantine-inspected", "--quarantine-same-host"}); err != nil {
			t.Fatal(err)
		}
		if handled, err := act(); !handled || err == nil || err.Error() != want {
			t.Fatalf("recover: %v %v", handled, err)
		}
		if q.Check(id) == nil {
			t.Fatal("the intent was cleared")
		}
	})
}

// Without create, a missing data folder is refused, not made.
func TestInstanceLockWithoutCreateNeedsTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	if f, err := lockInstance(dir, false); err == nil {
		f.Close()
		t.Fatal("locked a missing folder")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the folder was made")
	}
}
