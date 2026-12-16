//go:build linux || darwin

package coordination

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func agentKey(t *testing.T, dir string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	state, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	return state.AgentDigestKey(ctx)
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAgentDigestKeyCreatedOnceAndReused(t *testing.T) {
	dir := privateDir(t)
	first, err := agentKey(t, dir) // also bootstraps a fresh state directory
	if err != nil || len(first) != 32 {
		t.Fatal(err)
	}
	info, err := os.Lstat(filepath.Join(dir, agentDigestKeyFile))
	if err != nil || info.Mode().Perm() != 0600 || !info.Mode().IsRegular() {
		t.Fatalf("key file: %v %v", info, err)
	}
	again, err := agentKey(t, dir)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatal("key changed across restarts", err)
	}
	if other, err := agentKey(t, privateDir(t)); err != nil || bytes.Equal(first, other) {
		t.Fatal("two agents share a key", err)
	}
	if err := os.Remove(filepath.Join(dir, agentDigestKeyFile)); err != nil {
		t.Fatal(err)
	}
	if rotated, err := agentKey(t, dir); err != nil || bytes.Equal(first, rotated) {
		t.Fatal("deleting the file did not rotate the key", err)
	}
}

func TestAgentDigestKeyRefusesBadFile(t *testing.T) {
	good := bytes.Repeat([]byte{7}, 32)
	write := func(t *testing.T, path string, data []byte, mode os.FileMode) {
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, setup := range map[string]func(t *testing.T, path string){
		"group readable": func(t *testing.T, p string) { write(t, p, good, 0640) },
		"short":          func(t *testing.T, p string) { write(t, p, good[:31], 0600) },
		"long":           func(t *testing.T, p string) { write(t, p, append(good, 0), 0600) },
		"empty":          func(t *testing.T, p string) { write(t, p, nil, 0600) },
		"directory": func(t *testing.T, p string) {
			if err := os.Mkdir(p, 0700); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, p string) {
			target := filepath.Join(t.TempDir(), "key")
			write(t, target, good, 0600)
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		},
		"dangling symlink": func(t *testing.T, p string) {
			if err := os.Symlink(p+"-missing", p); err != nil {
				t.Fatal(err)
			}
		},
		"hard link": func(t *testing.T, p string) {
			write(t, p, good, 0600)
			if err := os.Link(p, p+"-other"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := privateDir(t)
			if _, err := agentKey(t, dir); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, agentDigestKeyFile)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			setup(t, path)
			if key, err := agentKey(t, dir); err == nil || key != nil {
				t.Fatal("bad key file accepted")
			}
		})
	}
}
