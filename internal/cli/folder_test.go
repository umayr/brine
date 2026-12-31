package cli

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Names are what Brine says, and no name of it leads out of the folder that is
// cloned into.
func TestCloneStaysInItsFolder(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/git/local/brinectl.git/") {
			w.WriteHeader(http.StatusUnauthorized) // access with Git is on
			return
		}
		if r.URL.Path != "/api/stacks" {
			t.Error("asked for", r.URL.Path)
		}
		_, _ = io.WriteString(w, `[{"name":"../../out","host":"local"},{"name":"out","host":".."},{"name":"out","host":"."},
			{"name":"hooks","host":".git"},{"name":"b","host":"a/.."},{"name":"UP","host":"local"},
			{"name":"repo","host":"local","git":{}},{"name":"broken","unreadable":true}]`)
	}))
	t.Cleanup(server.Close)
	parent := t.TempDir()
	got := with(t, t.Context(), map[string]string{"BRINE_URL": server.URL, "BRINE_TOKEN": token}, "clone", filepath.Join(parent, "into"))
	if got.code != exitFailed || strings.Count(got.out, "its name cannot be a folder here") != 6 ||
		!strings.Contains(got.out, "its files come from a Git repository") || !strings.Contains(got.out, "Brine cannot read it") {
		t.Fatal(got)
	}
	var made []string
	if err := filepath.WalkDir(parent, func(path string, _ fs.DirEntry, err error) error {
		made = append(made, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(made, []string{parent, filepath.Join(parent, "into")}) {
		t.Error("made", made)
	}
}

func TestGitCredentialAnswersItsOwnAddressOnly(t *testing.T) {
	t.Parallel()
	ask := func(address, request string, flags ...string) (int, string) {
		var out, errs strings.Builder
		env := map[string]string{"BRINE_URL": address, "BRINE_TOKEN": token}
		code := Run(context.Background(), append([]string{"git-credential", "get"}, flags...), Env{
			Getenv: func(k string) string { return env[k] }, Home: t.TempDir(), In: strings.NewReader(request), Out: &out, Err: &errs})
		if strings.Contains(errs.String(), token) {
			t.Error("the token is in an error:", errs.String())
		}
		return code, out.String()
	}
	given := "username=brinectl\npassword=" + token + "\n"
	for _, one := range []struct {
		address, asked, want string
	}{
		{"https://brine.example.com", "protocol=https\nhost=brine.example.com\n", given},
		{"https://brine.example.com", "capability[]=authtype\nprotocol=https\nhost=BRINE.example.com:443\n", given},
		{"https://brine.example.com:8443", "protocol=https\nhost=brine.example.com:8443\n", given},
		{"https://brine.example.com", "protocol=http\nhost=brine.example.com\n", ""},
		{"https://brine.example.com", "protocol=https\nhost=brine.example.com:8443\n", ""},
		{"https://brine.example.com:8443", "protocol=https\nhost=brine.example.com\n", ""},
		{"https://brine.example.com", "protocol=https\nhost=brine.example.com.evil.test\n", ""},
		{"https://brine.example.com", "protocol=https\nhost=example.com\n", ""},
		{"https://brine.example.com", "protocol=ssh\nhost=brine.example.com\n", ""},
		{"https://brine.example.com", "\n", ""},
	} {
		if code, out := ask(one.address, one.asked+"\n"); code != exitDone || out != one.want {
			t.Errorf("%s asked of a login to %s: %d %q", one.asked, one.address, code, out)
		}
	}
	// http to another machine shows the token on the way.
	plain := "protocol=http\nhost=brine.example.com\n\n"
	if code, out := ask("http://brine.example.com", plain); code == exitDone || out != "" {
		t.Error("given over http:", code, out)
	}
	if code, out := ask("http://brine.example.com", plain, "--insecure-http"); code != exitDone || out != given {
		t.Error(code, out)
	}
}

// The setting that clone writes runs the brinectl that wrote it, else the one on
// the PATH, and says what to do where there is none.
func TestHelperOfAClone(t *testing.T) {
	t.Parallel()
	bin, path := t.TempDir(), t.TempDir()
	program := func(dir, name, says string) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte("#!/bin/sh\necho "+says+" \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return file
	}
	self := program(bin, "brine's ctl", "self")
	run := func(self string) string {
		c := &call{Env: Env{Self: self}}
		// As git runs a helper that begins with "!".
		cmd := exec.Command("sh", "-c", strings.TrimPrefix(c.helper("/the folder's"), "!")+" get")
		cmd.Env = []string{"PATH=" + path}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return string(out)
	}
	if got := run(self); got != "self git-credential get\n" {
		t.Errorf("%q", got)
	}
	gone := filepath.Join(bin, "gone")
	if got := run(gone); got != "brinectl is not on the PATH, so Git has no token for Brine. Put brinectl on the PATH, or run \"brinectl clone\" in /the folder's again.\n" {
		t.Errorf("%q", got)
	}
	program(path, "brinectl", "found")
	if got := run(gone); got != "found git-credential get\n" {
		t.Errorf("%q", got)
	}
}
