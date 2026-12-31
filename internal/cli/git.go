package cli

// The user's own git, which is the only way files go between a folder and
// Brine, and brinectl as the helper it asks for the token.

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// redirects are the variables that would have git work on another repository
// than the folder it is told of.
var redirects = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_NAMESPACE"}

// gitCommand is git in dir. What is asked of it is never waited for at a
// terminal, and what it says is in English, so that it can be read.
func (c *call) gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	environ := c.Environ
	if environ == nil {
		environ = os.Environ()
	}
	cmd.Env = slices.DeleteFunc(slices.Clone(environ), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains(redirects, name)
	})
	// brinectl reads it again when git asks for the token, in another folder.
	if file := c.Getenv("BRINE_TOKEN_FILE"); file != "" {
		if at, err := filepath.Abs(file); err == nil {
			cmd.Env = append(cmd.Env, "BRINE_TOKEN_FILE="+at)
		}
	}
	// So that git takes away what it has half made.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// gitError is a git that did not do what it was asked.
type gitError struct {
	out, said string
	err       error
}

func (e *gitError) Error() string {
	if errors.Is(e.err, exec.ErrNotFound) {
		return "git is not installed, or not on the PATH"
	}
	if lines := e.remote(); len(lines) > 0 {
		return strings.Join(lines, " ")
	}
	var lines []string
	for line := range strings.Lines(e.said) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "hint:") {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "git: " + e.err.Error()
	}
	return strings.Join(lines, " ")
}

// remote are the lines that Brine said.
func (e *gitError) remote() []string {
	var out []string
	for line := range strings.Lines(e.said) {
		if said, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "remote:"); ok {
			if said = strings.TrimSpace(said); said != "" {
				out = append(out, said)
			}
		}
	}
	return out
}

// has reports whether git said one of words.
func (e *gitError) has(words ...string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(e.said, w) })
}

// git runs git in dir and returns what it printed. Its failure is a *gitError.
func (c *call) git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := c.gitCommand(ctx, dir, args...)
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "LC_ALL=C")
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Run(); err != nil {
		return out.String(), &gitError{out: out.String(), said: said.String(), err: err}
	}
	return out.String(), nil
}

// workDir is the folder the command is run in.
func (c *call) workDir() string { return cmp.Or(c.Dir, ".") }

// address is where Git finds a stack.
func (c *call) address(stack string) string { return c.base + "/git/" + stack + ".git" }

// helperKey is the setting of the helpers that Git asks for this Brine's
// address, and for no other.
func (c *call) helperKey() string { return "credential." + c.base + ".helper" }

// helper is the shell command by which Git asks brinectl for the token. It runs
// the brinectl that wrote it, so that it works where Git has a shorter PATH than
// a terminal, as an editor's has, and no other program of that name is asked.
// Once that one is gone, as after an upgrade into another folder, it takes the
// one on the PATH.
func (c *call) helper(folder string) string {
	insecure := ""
	if c.insecure {
		insecure = " --insecure-http"
	}
	missing := "brinectl is not on the PATH, so Git has no token for Brine. Put brinectl on the PATH, or run \"brinectl clone\" in " + folder + " again."
	return `!f() { b=` + shellQuote(cmp.Or(c.Self, "brinectl")) + `; [ -x "$b" ] || b=brinectl; ` +
		`if command -v "$b" >/dev/null 2>&1; then "$b" git-credential` + insecure + ` "$@"; else echo ` + shellQuote(missing) + ` >&2; fi; }; f`
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// withHelper is what goes before a command of git that asks Brine: the helpers
// set elsewhere are put aside for its address, so that none of them is handed
// the token to keep, and brinectl is asked.
func (c *call) withHelper(folder string) []string {
	return []string{"-c", c.helperKey() + "=", "-c", c.helperKey() + "=" + c.helper(folder)}
}

// setHelper writes the same to the clone's own config, for git run by hand.
func (c *call) setHelper(ctx context.Context, clone, folder string) error {
	want := c.helper(folder)
	if have, err := c.git(ctx, clone, "config", "--local", "--get-all", c.helperKey()); err == nil && have == "\n"+want+"\n" {
		return nil
	}
	if _, err := c.git(ctx, clone, "config", "--local", "--replace-all", c.helperKey(), ""); err != nil {
		return err
	}
	_, err := c.git(ctx, clone, "config", "--local", "--add", c.helperKey(), want)
	return err
}

// gitCredential answers Git's question for a password, as a credential helper
// does. It gives the token for the address of the Brine that brinectl is logged
// in to and for nothing else, and keeps nothing that Git would have it store.
func gitCredential(ctx context.Context, c *call) (int, error) {
	if c.args[0] != "get" {
		return exitDone, nil
	}
	asked := map[string]string{}
	for range 100 {
		line, err := c.line(ctx)
		if err != nil {
			return 0, err
		}
		if line == "" {
			break
		}
		key, value, _ := strings.Cut(line, "=")
		asked[key] = value
	}
	address, token, err := target(c.Env)
	if err != nil {
		return 0, err
	}
	at, err := parseAddress(address, true)
	if err != nil {
		return 0, err
	}
	u := &url.URL{Scheme: asked["protocol"], Host: asked["host"]}
	if u.Scheme != at.Scheme || !strings.EqualFold(u.Hostname(), at.Hostname()) || port(u) != port(at) {
		return exitDone, nil
	}
	// Says where http is not allowed, and that the token is one line.
	if c.client, err = dial(c.Version, address, token, c.insecure); err != nil {
		return 0, err
	}
	fmt.Fprintf(c.Out, "username=brinectl\npassword=%s\n", c.token)
	return exitDone, nil
}

// gitOff reports whether access with Git is off: then there is nothing at any
// of its addresses, and else one asked without a token asks for it.
func (c *call) gitOff(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.address("local/brinectl")+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return false
	}
	r.Header.Set("User-Agent", c.agent)
	resp, err := c.http.Do(r)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusNotFound
}

func (c *call) gitIsOff() error {
	return &failure{exitRefused, "access with Git is off in this Brine. An owner turns it on at " + c.base + "/settings/git, with the switch Git access"}
}
