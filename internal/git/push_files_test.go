package git

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/gitcred"
)

// A server that lets the saved credential read and not write.
func TestAReadOnlyCredentialPushesNothing(t *testing.T) {
	isolate(t)
	ctx := context.Background()
	root, _ := bareRepo(t)
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	asked := false
	forge := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, ok := r.BasicAuth()
		switch {
		case !ok || password != testToken:
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			w.WriteHeader(http.StatusUnauthorized)
		case strings.Contains(r.URL.String(), "git-receive-pack"):
			asked = true
			w.WriteHeader(http.StatusForbidden)
		default:
			backend.ServeHTTP(w, r)
		}
	}))
	defer forge.Close()
	t.Setenv("GIT_SSL_NO_VERIFY", "1") // synthetic certificates

	store := gitcred.Open(t.TempDir())
	entry, err := gitcred.NewHTTPS(strings.TrimPrefix(forge.URL, "https://"), testUser, testToken)
	if err == nil {
		err = store.Save(entry)
	}
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{Binary: "git", Credentials: store}
	dest := filepath.Join(t.TempDir(), "clone")
	if err := r.Clone(ctx, forge.URL+"/repo.git", "main", dest); err != nil {
		t.Fatal(err)
	}
	changes := []FileChange{{Path: "compose.pkl", Text: "a = 1\n"}}
	review, err := r.ReviewFiles(ctx, dest, changes)
	if err != nil {
		t.Fatal(err)
	}
	err = r.PushFiles(ctx, dest, forge.URL+"/repo.git", "main", changes, review.Token, "change", func(string) error { return nil })
	if !asked || !errors.Is(err, ErrSignIn) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("asked %v: %v", asked, err)
	}
}

func TestRefusalIsOnlyWhatTheRemoteSaid(t *testing.T) {
	for report, want := range map[string]string{
		"To x\n!\ta:refs/heads/main\t[remote rejected] (protected branch hook declined)\nDone\n": "[remote rejected] (protected branch hook declined)",
		"To x\n!\ta:refs/heads/main\t[rejected] (fetch first)\nDone\n":                           "[rejected] (fetch first)",
		"To x\n!\ta:refs/heads/main\t[remote failure] (remote failed to report status)\nDone\n":  "",
		"": "",
	} {
		if got := refusal(report); got != want {
			t.Errorf("%q: %q, want %q", report, got, want)
		}
	}
}
