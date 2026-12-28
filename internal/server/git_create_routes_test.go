//go:build linux || darwin

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/testutil"
)

// gitServer answers every request as the owner's token.
func gitServer(t *testing.T, d Deps) http.Handler {
	t.Helper()
	var err error
	if d.Auth, err = auth.New(auth.Config{User: "admin", Password: "fixture-only-password", APIToken: "fixture-token"}); err != nil {
		t.Fatal(err)
	}
	s := newServer(t, d)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer fixture-token")
		s.router.ServeHTTP(w, r)
	})
}

func TestGitCreateRoutes(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"api", "web"} {
		for _, scenario := range []string{"slow-success", "cancel", "expiry", "conflict"} {
			t.Run(route+"/"+scenario, func(t *testing.T) {
				root := t.TempDir()
				st := testutil.Stacks(t, root)
				bin := filepath.Join(t.TempDir(), "fake-git")
				script := "#!/bin/sh\nfor last do :; done\nmkdir -p \"$last/nested\"\nprintf ok > \"$last/nested/custom.pkl\"\nsleep 0.2\n"
				testutil.OK(t, os.WriteFile(bin, []byte(script), 0700))
				if scenario == "conflict" {
					testutil.OK(t, os.Mkdir(filepath.Join(root, "stacks", "demo"), 0700))
					testutil.Write(t, filepath.Join(root, "stacks", "demo", "keep"), "safe")
				}
				// Generous, because a loaded machine runs the fake git slowly.
				timeout := 10 * time.Second
				if scenario == "expiry" {
					timeout = 50 * time.Millisecond
				}
				cfg := config.Default()
				cfg.RequestTimeout, cfg.DeployTimeout = 20*time.Millisecond, timeout
				router := gitServer(t, Deps{Config: cfg, Stacks: st, Git: &git.Runner{Binary: bin}})
				var req *http.Request
				if route == "api" {
					req = httptest.NewRequest("POST", "/api/stacks/git", strings.NewReader(`{"name":"demo","git":{"url":"synthetic","folder":"nested"},"entrypoint":"custom.pkl"}`))
				} else {
					form := url.Values{"name": {"demo"}, "git_url": {"synthetic"}, "git_folder": {"nested"}, "git_entrypoint": {"custom.pkl"}}
					req = httptest.NewRequest("POST", "/web/stacks/git", strings.NewReader(form.Encode()))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				if scenario == "cancel" {
					ctx, cancel := context.WithCancel(req.Context())
					defer cancel()
					req = req.WithContext(ctx)
					time.AfterFunc(50*time.Millisecond, cancel)
				}
				w := httptest.NewRecorder()
				start := time.Now()
				router.ServeHTTP(w, req)
				if scenario == "slow-success" {
					if time.Since(start) < 100*time.Millisecond {
						t.Fatal("fake clone did not exceed ordinary timeout")
					}
					if route == "api" && w.Code != http.StatusCreated {
						t.Fatalf("status %d: %s", w.Code, w.Body.String())
					}
					if route == "web" && w.Header().Get("HX-Redirect") != "/stacks/local/demo" {
						t.Fatalf("redirect %q body %s", w.Header().Get("HX-Redirect"), w.Body.String())
					}
					stack, err := st.Get("demo")
					if err != nil {
						t.Fatal(err)
					}
					want := filepath.Join(root, "stacks", "demo", "repo", "nested", "custom.pkl")
					if stack.PklPath != want {
						t.Fatalf("path %q want %q", stack.PklPath, want)
					}
				} else {
					if route == "api" && w.Code == http.StatusCreated {
						t.Fatal("unexpected success")
					}
					if route == "web" && w.Header().Get("HX-Redirect") != "" {
						t.Fatal("unexpected redirect")
					}
					if scenario == "conflict" {
						b, err := os.ReadFile(filepath.Join(root, "stacks", "demo", "keep"))
						if err != nil || string(b) != "safe" {
							t.Fatalf("existing data changed: %q %v", b, err)
						}
					} else if _, err := os.Lstat(filepath.Join(root, "stacks", "demo")); !os.IsNotExist(err) {
						t.Fatalf("final stack residue: %v", err)
					}
				}
				entries, err := os.ReadDir(filepath.Join(root, "stacks"))
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if e.Name() != "demo" {
						t.Fatalf("staging residue: %s", e.Name())
					}
				}
			})
		}
	}
}

// A Git stack whose maker cannot be saved is taken back, and the page says that
// there is none.
func TestGitCreateTakesBackAStackWithoutItsMaker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := testutil.Stacks(t, root)
	bin := filepath.Join(t.TempDir(), "fake-git")
	testutil.OK(t, os.WriteFile(bin, []byte("#!/bin/sh\nfor last do :; done\nmkdir -p \"$last\"\necho ok > \"$last/compose.pkl\"\n"), 0700))
	router := gitServer(t, Deps{Stacks: st, Git: &git.Runner{Binary: bin}})
	testutil.Forgetful(st) // in place of the server's own observer
	req := httptest.NewRequest("POST", "/web/stacks/git", strings.NewReader("name=demo&git_url=fake"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Header().Get("HX-Redirect") != "" || !strings.Contains(w.Body.String(), "Stack not created: who made it could not be saved") {
		t.Fatalf("%q %s", w.Header().Get("HX-Redirect"), w.Body.String())
	}
	if _, err := os.Lstat(filepath.Join(root, "stacks", "demo")); !os.IsNotExist(err) {
		t.Fatalf("the stack is still there: %v", err)
	}
}
