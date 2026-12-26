//go:build unix

package loader

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fake is a stand-in for Pkl, as a program holds it, and its sum.
func fake(script string) ([]byte, string) {
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	_, _ = w.Write([]byte(script))
	_ = w.Close()
	sum := sha256.Sum256([]byte(script))
	return packed.Bytes(), hex.EncodeToString(sum[:])
}

// forget drops what this process holds, as its end would.
func forget() {
	unpackMu.Lock()
	defer unpackMu.Unlock()
	for dir, lock := range held {
		lock.Close()
		delete(held, dir)
	}
}

func TestUnpackWritesAgainWhatWasChanged(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(forget)
	script := "#!/bin/sh\necho Pkl\n"
	packed, sum := fake(script)
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			if _, err := unpack(t.Context(), root, packed, sum); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	path := filepath.Join(root, PklVersion, "pkl")
	for _, damage := range []string{"#!/bin/sh\necho other\n", "#!/bin"} {
		forget()
		if err := os.WriteFile(path, []byte(damage), 0o755); err != nil {
			t.Fatal(err)
		}
		half := filepath.Join(root, PklVersion, ".pkl-cut-off")
		if err := os.WriteFile(half, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := unpack(t.Context(), root, packed, sum); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(path); string(got) != script {
			t.Fatalf("after %q: %q", damage, got)
		}
		if _, err := os.Stat(half); !os.IsNotExist(err) {
			t.Fatal("a half-written copy stayed", err)
		}
	}
}

func TestUnpackKeepsNothingThatIsWrongOrDoesNotRun(t *testing.T) {
	t.Cleanup(forget)
	wrong, _ := fake("#!/bin/sh\n")
	noLoader, noLoaderSum := fake("#!/no/such/loader\n")
	for want, c := range map[string]struct {
		packed []byte
		sum    string
	}{"not the pinned one": {wrong, "0000"}, "needs glibc": {noLoader, noLoaderSum}} {
		root := t.TempDir()
		if _, err := unpack(t.Context(), root, c.packed, c.sum); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v, want %q", err, want)
		}
		if left, _ := filepath.Glob(filepath.Join(root, PklVersion, "*pkl*")); len(left) != 0 {
			t.Fatal(left)
		}
	}
	if _, err := unpack(t.Context(), "relative", wrong, "0000"); err == nil || !strings.Contains(err.Error(), "DILL_PKL_PATH") {
		t.Fatal(err)
	}
}

// Only an older copy that a program unpacked and none runs is removed.
func TestUnpackRemovesOlderCopiesNobodyRuns(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(forget)
	folder := func(version string, unpacked bool) string {
		dir := filepath.Join(root, version)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if unpacked {
			if err := os.WriteFile(filepath.Join(dir, lockName), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	unused, run, downloaded, newer := folder("0.9.0", true), filepath.Join(root, "0.10.0"), folder("0.8.0", false), folder("99.0.0", true)
	running, err := hold(run)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	packed, sum := fake("#!/bin/sh\n")
	if _, err := unpack(t.Context(), root, packed, sum); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(unused); !os.IsNotExist(err) {
		t.Fatal("the unused older copy stayed", err)
	}
	for _, dir := range []string{run, downloaded, newer} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		}
	}
}

// The order in a program with its own Pkl, and in one without.
func TestFind(t *testing.T) {
	t.Cleanup(forget)
	stub := func(dir string) string {
		path := filepath.Join(dir, "pkl")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	onPath, named, data := stub(t.TempDir()), stub(t.TempDir()), t.TempDir()
	t.Setenv("PATH", filepath.Dir(onPath))
	find := func(want string) {
		t.Helper()
		if got, err := Find(t.Context(), "", data); err != nil || got != want {
			t.Fatalf("%q %v, want %q", got, err, want)
		}
	}
	t.Setenv("DILL_PKL_PATH", "")
	find(onPath)
	t.Setenv("DILL_PKL_PATH", named)
	find(named)

	packed, sum := fake("#!/bin/sh\n")
	old, url := toolchain.SHA256, ""
	if url, _ = releaseURL(); url == "" {
		t.Skip("no pkl for this system")
	}
	toolchain.SHA256, own = map[string]string{filepath.Base(url): sum}, packed
	t.Cleanup(func() { toolchain.SHA256, own = old, nil })
	find(named)
	t.Setenv("DILL_PKL_PATH", "")
	find(filepath.Join(data, PklVersion, "pkl")) // and not the one in PATH
}
