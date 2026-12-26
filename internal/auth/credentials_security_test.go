//go:build linux || darwin

package auth

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func putCredentials(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

var syntheticCredentials = syntheticDocument(storedCredentials{User: "admin", Password: mustHash("synthetic-login"), APIToken: hashToken("synthetic-api")})

func mustHash(password string) passwordHash {
	h, err := hashPassword(password)
	if err != nil {
		panic(err)
	}
	return h
}

func syntheticDocument(c storedCredentials) string {
	data, err := encodeCredentials(c)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// startOn is one startup on a data folder: what it generated and the file it used.
func startOn(dir, user, password, token string) (Generated, string, error) {
	_, generated, path, err := NewWithCredentials(Config{User: user, Password: password, APIToken: token}, dir)
	return generated, path, err
}

func storedAt(t *testing.T, dir string) storedCredentials {
	t.Helper()
	data, err := os.ReadFile(CredentialsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseCredentials(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCredentialStateRejectsUnsafeFilesBeforeReading(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"symlink", "symlink-missing-secret", "hardlink", "directory", "fifo", "permissive", "malformed", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			base := credentialTestDir(t)
			state := filepath.Join(base, "state")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(base, "external-synthetic-login")
			original := syntheticCredentials
			if kind == "symlink-missing-secret" {
				original = `{"user":"synthetic-login"}`
			}
			putCredentials(t, target, original)
			// A symlink must never cause either an external read or chmod/write.
			if err := os.Chmod(target, 0644); err != nil {
				t.Fatal(err)
			}
			path := CredentialsPath(state)
			var err error
			switch kind {
			case "symlink", "symlink-missing-secret":
				err = os.Symlink(target, path)
			case "hardlink":
				if err = os.Chmod(target, 0600); err == nil {
					err = os.Link(target, path)
				}
			case "directory":
				err = os.Mkdir(path, 0700)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			case "permissive":
				putCredentials(t, path, original)
				err = os.Chmod(path, 0644)
			case "malformed":
				putCredentials(t, path, `{"password":"synthetic-parse-canary",`)
			case "oversize":
				putCredentials(t, path, strings.Repeat("synthetic-parse-canary", 4096))
			}
			if err != nil {
				t.Fatal(err)
			}
			g, p, err := startOn(state, "", "", "")
			if err == nil || g != (Generated{}) || p != "" {
				t.Fatal("unsafe credential file accepted")
			}
			if strings.Contains(err.Error(), base) || strings.Contains(err.Error(), "synthetic-") {
				t.Fatal("unsafe error disclosed input or path")
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != original {
				t.Fatal("external target modified")
			}
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			want := os.FileMode(0644)
			if kind == "hardlink" {
				want = 0600
			}
			if info.Mode().Perm() != want {
				t.Fatal("external target chmodded")
			}
		})
	}
}

func TestCredentialStateRejectsUnsafeDirectories(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"state-symlink", "parent-symlink", "writable-parent", "permissive-state", "sticky-parent"} {
		t.Run(kind, func(t *testing.T) {
			base := credentialTestDir(t)
			parent := filepath.Join(base, "parent")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(parent, "state")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			putCredentials(t, CredentialsPath(state), syntheticCredentials)
			path := state
			switch kind {
			case "state-symlink":
				path = filepath.Join(parent, "alias")
				if err := os.Symlink(state, path); err != nil {
					t.Fatal(err)
				}
			case "parent-symlink":
				alias := filepath.Join(base, "alias")
				if err := os.Symlink(parent, alias); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(alias, "state")
			case "writable-parent":
				if err := os.Chmod(parent, 0777); err != nil {
					t.Fatal(err)
				}
			case "permissive-state":
				if err := os.Chmod(state, 0755); err != nil {
					t.Fatal(err)
				}
			case "sticky-parent":
				if err := os.Chmod(parent, os.ModeSticky|0777); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := startOn(path, "", "", ""); err == nil {
				t.Fatal("unsafe state ancestry accepted")
			}
		})
	}
	t.Run("platform-temporary-ancestry", func(t *testing.T) {
		if runtime.GOOS == "linux" {
			info, err := os.Stat("/tmp")
			if err != nil || info.Mode().Perm()&0022 == 0 {
				t.Skip("/tmp is not writable on this host")
			}
			path := filepath.Join("/tmp", "brine-unsafe-not-created")
			if _, _, err := startOn(path, "", "", ""); err == nil {
				t.Fatal("writable /tmp accepted")
			}
		} else {
			info, err := os.Lstat("/var")
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Skip("/var is not an alias on this host")
			}
			if _, _, err := startOn("/var/brine-unsafe-not-created", "", "", ""); err == nil {
				t.Fatal("macOS /var alias followed")
			}
		}
	})
}

func TestCredentialStateOwnershipChecks(t *testing.T) {
	t.Parallel()
	st := unix.Stat_t{Mode: unix.S_IFREG | 0600, Uid: uint32(os.Geteuid()), Nlink: 1}
	if !credentialFileSafe(&st) {
		t.Fatal("normal file rejected")
	}
	st.Uid++
	if credentialFileSafe(&st) {
		t.Fatal("foreign ownership accepted")
	}
	st.Uid--
	st.Nlink++
	if credentialFileSafe(&st) {
		t.Fatal("multiple links accepted")
	}
}

func TestCredentialMissingSecretFillAndOverrides(t *testing.T) {
	t.Parallel()
	password, token := mustHash("synthetic-password"), hashToken("synthetic-token")
	for _, partial := range []storedCredentials{{Password: password}, {APIToken: token}} {
		state := credentialTestDir(t)
		path := CredentialsPath(state)
		putCredentials(t, path, syntheticDocument(partial))
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		g, _, err := startOn(state, "admin", "", "")
		if err != nil || (g.Password == "") == (g.APIToken == "") {
			t.Fatal("exactly the missing secret was not filled", err)
		}
		filled := storedAt(t, state)
		if !partial.Password.empty() && string(filled.Password.Key) != string(password.Key) || partial.APIToken != nil && string(filled.APIToken) != string(token) {
			t.Fatal("existing secret changed")
		}
		after, err := os.Stat(path)
		if err != nil || os.SameFile(before, after) {
			t.Fatal("fill was not atomic replacement")
		}
		complete, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, override := range []string{"", "explicit-password"} {
			a, g, _, err := NewWithCredentials(Config{User: "admin", Password: override}, state)
			if err != nil || g.Password != "" || g.APIToken != "" {
				t.Fatal("filled credentials not reused", err)
			}
			if override != "" && !a.login.verify("admin", override) {
				t.Fatal("partial override broken")
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(complete) {
				t.Fatal("complete stored credentials unexpectedly overwritten")
			}
		}
	}
	// Both explicit secrets bypass even a deliberately unsafe state path.
	unsafe := filepath.Join(credentialTestDir(t), "link")
	if err := os.Symlink("/does-not-exist", unsafe); err != nil {
		t.Fatal(err)
	}
	a, g, path, err := NewWithCredentials(Config{User: "me", Password: "pw", APIToken: "tok"}, unsafe)
	if err != nil || g != (Generated{}) || path != "" || !a.login.verify("me", "pw") {
		t.Fatal("explicit credentials touched storage")
	}
}

func TestCredentialConcurrentCreateAndFill(t *testing.T) {
	t.Parallel()
	for _, fill := range []bool{false, true} {
		state := filepath.Join(credentialTestDir(t), "state")
		if fill {
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			putCredentials(t, CredentialsPath(state), syntheticDocument(storedCredentials{Password: mustHash("synthetic-existing")}))
		}
		const count = 16
		var wg sync.WaitGroup
		results := make([]Generated, count)
		errs := make([]error, count)
		for i := range results {
			wg.Add(1)
			go func(i int) { defer wg.Done(); results[i], _, errs[i] = startOn(state, "", "", "") }(i)
		}
		wg.Wait()
		n := 0
		for i := range results {
			if errs[i] != nil {
				t.Fatal("concurrent caller failed", errs[i])
			}
			if results[i].APIToken != "" {
				n++
			}
		}
		if n != 1 {
			t.Fatal("secrets were generated other than once")
		}
		entries, err := os.ReadDir(state)
		if err != nil || len(entries) != 1 || entries[0].Name() != "credentials.json" {
			t.Fatal("temporary credential material retained")
		}
	}
}

// Exercise the OS lock across processes as well as goroutines. The child only
// writes its result to a private test fixture, never to test/service output.
func TestCredentialProcessLock(t *testing.T) {
	t.Parallel()
	if state := os.Getenv("BRINE_TEST_CREDENTIAL_PROCESS_STATE"); state != "" {
		g, _, err := startOn(state, "", "", "")
		if err != nil {
			t.Fatal("child credential resolution failed")
		}
		if err := os.WriteFile(os.Getenv("BRINE_TEST_CREDENTIAL_PROCESS_RESULT"), []byte(g.APIToken), 0600); err != nil {
			t.Fatal("child result failed")
		}
		return
	}
	base := credentialTestDir(t)
	state := filepath.Join(base, "state")
	const count = 4
	commands := make([]*exec.Cmd, count)
	for i := range commands {
		result := filepath.Join(base, string(rune('a'+i)))
		cmd := exec.Command(os.Args[0], "-test.run=^TestCredentialProcessLock$", "-test.count=1")
		cmd.Env = append(os.Environ(), "BRINE_TEST_CREDENTIAL_PROCESS_STATE="+state, "BRINE_TEST_CREDENTIAL_PROCESS_RESULT="+result)
		commands[i] = cmd
		if err := cmd.Start(); err != nil {
			t.Fatal("child start failed")
		}
	}
	for _, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			t.Fatal("child failed")
		}
	}
	n := 0
	for i := range commands {
		b, err := os.ReadFile(filepath.Join(base, string(rune('a'+i))))
		if err != nil {
			t.Fatal("child result missing")
		}
		if len(b) != 0 {
			n++
		}
	}
	if n != 1 {
		t.Fatal("processes generated credentials other than once")
	}
}

// Startup does not wait without a word while another process holds the data
// folder: it waits a few seconds, then says so.
func TestCredentialStartupNamesAHeldLock(t *testing.T) {
	state := filepath.Join(credentialTestDir(t), "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(state, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer func(wait time.Duration) { startupLockWait = wait }(startupLockWait)
	startupLockWait = 300 * time.Millisecond
	start := time.Now()
	if _, _, err := startOn(state, "", "", ""); !errors.Is(err, ErrDataLocked) {
		t.Fatalf("held lock: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("startup waited past its bound")
	}
	// Released in time, startup goes on.
	go func() { time.Sleep(100 * time.Millisecond); unix.Flock(fd, unix.LOCK_UN) }()
	if _, _, err := startOn(state, "", "", ""); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestCredentialDescriptorPinsDirectoryAndRejectsChangedEntry(t *testing.T) {
	t.Parallel()
	base := credentialTestDir(t)
	path := filepath.Join(base, "state")
	s, err := openCredentialState(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	if _, exists, err := s.read(); err != nil || exists {
		t.Fatal("new state not empty")
	}
	// A path replacement after traversal cannot redirect writes.
	moved := filepath.Join(base, "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(base, "external")
	if err := os.Mkdir(external, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, path); err != nil {
		t.Fatal(err)
	}
	if err := s.write([]byte(syntheticCredentials)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(CredentialsPath(external)); !os.IsNotExist(err) {
		t.Fatal("write followed replaced directory")
	}
	// Keep operating through the pinned descriptor, then inject a target swap
	// between read and replace. The external file must remain untouched.
	if _, _, err := s.read(); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "target")
	putCredentials(t, target, "synthetic-external-target")
	if err := os.Remove(CredentialsPath(moved)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, CredentialsPath(moved)); err != nil {
		t.Fatal(err)
	}
	if err := s.write([]byte("replacement")); err == nil {
		t.Fatal("changed entry replaced")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "synthetic-external-target" {
		t.Fatal("external race target changed")
	}
}
