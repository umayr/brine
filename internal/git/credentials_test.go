//go:build linux || darwin

package git

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/umayr/brine/internal/gitcred"
)

const (
	testUser  = "synthetic-user"
	testToken = "synthetic-token-9b1f"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// bareRepo makes repo.git under a new folder, with one commit, and returns the
// folder and a function that pushes another.
func bareRepo(t *testing.T) (string, func()) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "work")
	gitIn(t, root, "init", "--bare", "--initial-branch=main", "repo.git")
	gitIn(t, root, "clone", "repo.git", "work")
	n := 0
	commit := func() {
		n++
		if err := os.WriteFile(filepath.Join(work, "file"), []byte(strings.Repeat("x", n)), 0o600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, work, "add", "file")
		gitIn(t, work, "commit", "-m", "change")
		gitIn(t, work, "push", "origin", "HEAD:main")
	}
	commit()
	return root, commit
}

// isolate keeps the developer's Git settings and credential stores out.
func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
}

func TestHTTPSCredentialGoesOnlyToItsHost(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	root, commit := bareRepo(t)

	var mu sync.Mutex
	var elsewhere []string
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		elsewhere = append(elsewhere, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="other"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()

	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	forge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/moved.git") {
			http.Redirect(w, r, other.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		if user, password, ok := r.BasicAuth(); !ok || user != testUser || password != testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer forge.Close()
	t.Setenv("GIT_SSL_NO_VERIFY", "1") // synthetic certificates

	store := gitcred.Open(t.TempDir())
	entry, err := gitcred.NewHTTPS(strings.TrimPrefix(forge.URL, "https://"), testUser, testToken)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Binary: "git", Credentials: store}
	url := forge.URL + "/repo.git"
	if err := r.Clone(ctx, url, "main", filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("cloned a private repository without a credential")
	}
	if err := store.Save(entry); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "clone")
	if err := r.Clone(ctx, url, "main", dest); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(dest, ".git", "config"))
	if err != nil || bytes.Contains(config, []byte(testToken)) || bytes.Contains(config, []byte("credential")) {
		t.Fatalf("the checkout keeps the credential: %s %v", config, err)
	}
	commit()
	if changed, err := r.Pull(ctx, dest); err != nil || !changed {
		t.Fatal(changed, err)
	}

	// A redirect to another host gets no credential.
	if err := r.Clone(ctx, forge.URL+"/moved.git", "main", filepath.Join(t.TempDir(), "moved")); err == nil {
		t.Fatal("followed a redirect to a clone")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(elsewhere) == 0 {
		t.Fatal("the redirect was never followed, so nothing was tested")
	}
	for _, header := range elsewhere {
		if header != "" {
			t.Fatalf("the other host was sent %q", header)
		}
	}

	// Neither the command line nor the environment holds the token.
	authed, done, err := r.authorize(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.command(authed, "fetch")
	if all := strings.Join(append(cmd.Args, cmd.Env...), "\n"); strings.Contains(all, testToken) {
		t.Fatal("the token is in the command line or environment")
	}
	done()
}

func TestURLWithAPasswordIsRefused(t *testing.T) {
	for url, refused := range map[string]bool{
		"https://u:p@example.invalid/r.git":    true,
		"https://token@example.invalid/r.git":  true,
		"ssh://git:p@example.invalid/r.git":    true,
		"ssh://git@example.invalid:22/r.git":   false,
		"git@example.invalid:o/r.git":          false,
		"https://example.invalid/o/r@v1.git":   false,
		"HTTPS://u:p@example.invalid/repo.git": true,
	} {
		if got := gitcred.CheckURL(url) != nil; got != refused {
			t.Errorf("%s: refused %v", url, got)
		}
	}
	err := New().Clone(context.Background(), "https://u:synthetic@example.invalid/r.git", "main", t.TempDir())
	if msg := CreateFailure(err); !strings.Contains(msg, "Settings → Git") || strings.Contains(msg, "synthetic") {
		t.Fatal(msg)
	}
}

func syntheticKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	return signer, string(pem.EncodeToMemory(block))
}

// sshForge serves git-upload-pack for root to the one client key.
func sshForge(t *testing.T, root string, host ssh.Signer, client ssh.PublicKey) string {
	t.Helper()
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), client.Marshal()) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}}
	config.AddHostKey(host)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	serve := func(conn net.Conn) {
		defer conn.Close()
		_, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		for next := range channels {
			channel, requests, err := next.Accept()
			if err != nil {
				return
			}
			for req := range requests {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				cmd := exec.Command("git", "upload-pack", filepath.Join(root, "repo.git"))
				stdin, _ := cmd.StdinPipe()
				cmd.Stdout = channel
				if cmd.Start() == nil {
					go func() { _, _ = io.Copy(stdin, channel); stdin.Close() }()
					_ = cmd.Wait()
				}
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				break
			}
			channel.Close()
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return listener.Addr().String()
}

func TestSSHCredentialChecksTheHostKey(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh client")
	}
	isolate(t)
	ctx := context.Background()
	root, commit := bareRepo(t)
	hostKey, _ := syntheticKey(t)
	wrongKey, _ := syntheticKey(t)
	clientKey, private := syntheticKey(t)
	address := sshForge(t, root, hostKey, clientKey.PublicKey())
	url := "ssh://git@" + address + "/repo.git"
	line := func(k ssh.Signer) string { return string(ssh.MarshalAuthorizedKey(k.PublicKey())) }

	if _, err := gitcred.NewSSH(address, private, line(hostKey), ""); err == nil {
		t.Fatal("a host key was accepted unconfirmed")
	}
	if _, err := gitcred.NewSSH(address, private, line(hostKey), ssh.FingerprintSHA256(wrongKey.PublicKey())); err == nil {
		t.Fatal("another key's fingerprint confirmed this one")
	}
	store := gitcred.Open(t.TempDir())
	save := func(host ssh.Signer) {
		// As ssh-keyscan prints it.
		entry, err := gitcred.NewSSH(address, private, "# comment\n[127.0.0.1]:1 "+line(host), ssh.FingerprintSHA256(host.PublicKey()))
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Save(entry); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runner{Binary: "git", Credentials: store}

	save(wrongKey)
	if err := r.Clone(ctx, url, "main", filepath.Join(t.TempDir(), "wrong")); err == nil {
		t.Fatal("cloned from a host with another key")
	}
	save(hostKey)
	dest := filepath.Join(t.TempDir(), "clone")
	if err := r.Clone(ctx, url, "main", dest); err != nil {
		t.Fatal(err)
	}
	commit()
	if changed, err := r.Pull(ctx, dest); err != nil || !changed {
		t.Fatal(changed, err)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].Fingerprints[0] != ssh.FingerprintSHA256(hostKey.PublicKey()) {
		t.Fatal(list, err)
	}
}

func TestUnreadableCredentialsStopGit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, gitcred.File), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Binary: "git", Credentials: gitcred.Open(dir)}
	err := r.Clone(context.Background(), "https://example.invalid/r.git", "main", filepath.Join(t.TempDir(), "c"))
	if err != gitcred.ErrUnreadable {
		t.Fatal(err)
	}
	if err := r.Credentials.Save(gitcred.Entry{Host: "a", Kind: "https"}); err != gitcred.ErrUnreadable {
		t.Fatal("an unreadable file was overwritten:", err)
	}
}
