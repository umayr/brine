package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type peopleRig struct {
	t                *testing.T
	a                *Authenticator
	dir              string
	user, password   string
	apiToken, cookie string
	csrf             string
}

func newPeopleRig(t *testing.T) *peopleRig {
	t.Helper()
	dir := filepath.Join(credentialTestDir(t), "data")
	a, creds, _, err := NewWithCredentials(Config{}, dir)
	if err != nil {
		t.Fatal(err)
	}
	routes := chi.NewRouter()
	routes.Get("/", func(http.ResponseWriter, *http.Request) {})
	a.SetRoutes(routes)
	rig := &peopleRig{t: t, a: a, dir: dir, user: creds.User, password: creds.Password, apiToken: creds.APIToken}
	if err := a.EnablePeople(dir); err != nil {
		t.Fatal(err)
	}
	if rig.cookie, err = a.StartSession(creds.User, RoleOwner); err != nil {
		t.Fatal(err)
	}
	rig.serve(rig.request(http.MethodGet, "/"), func(r *http.Request) { rig.csrf = a.CSRFFor(r) })
	return rig
}

func (rig *peopleRig) request(method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Accept", "application/json")
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: rig.cookie})
	r.Header.Set("X-CSRF-Token", rig.csrf)
	return r
}

func (rig *peopleRig) serve(r *http.Request, do func(*http.Request)) int {
	w := httptest.NewRecorder()
	rig.a.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if do != nil {
			do(r)
		}
	})).ServeHTTP(w, r)
	return w.Code
}

func (rig *peopleRig) bearer(token string, do func(*http.Request)) int {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return rig.serve(r, do)
}

func (rig *peopleRig) create(name string, role Role, life time.Duration) (secret string, err error) {
	rig.serve(rig.request(http.MethodPost, "/settings/tokens"), func(r *http.Request) {
		secret, err = rig.a.CreateToken(r, rig.password, name, role, life)
	})
	return secret, err
}

func (rig *peopleRig) tokens() (tokens []Token, err error) {
	rig.serve(rig.request(http.MethodGet, "/"), func(r *http.Request) { tokens, err = rig.a.Tokens(r) })
	return tokens, err
}

func (rig *peopleRig) document() string {
	b, err := os.ReadFile(filepath.Join(rig.dir, peopleFile))
	if err != nil {
		rig.t.Fatal(err)
	}
	return string(b)
}

func TestPersonalTokens(t *testing.T) {
	t.Parallel()
	rig := newPeopleRig(t)
	secret, err := rig.create("ci", RoleOwner, time.Hour)
	if err != nil || !strings.HasPrefix(secret, TokenPrefix) {
		t.Fatal(err)
	}
	if doc := rig.document(); strings.Contains(doc, secret) || strings.Contains(doc, strings.TrimPrefix(secret, TokenPrefix)) {
		t.Fatal("the token itself is stored")
	}
	var who string
	if code := rig.bearer(secret, func(r *http.Request) { who = rig.a.User(r) }); code != http.StatusOK || who != "token:ci" {
		t.Fatal(code, who)
	}
	for _, bad := range []struct {
		name string
		role Role
		life time.Duration
	}{{"ci", RoleViewer, time.Hour}, {"", RoleViewer, time.Hour}, {"a\nb", RoleViewer, time.Hour}, {"x", 0, time.Hour}, {"x", RoleViewer, 0}, {"x", RoleViewer, MaxTokenLife + 1}} {
		if _, err := rig.create(bad.name, bad.role, bad.life); !errors.Is(err, ErrTokenInput) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// Only an owner's own session, with the password, makes one.
	rig.serve(rig.request(http.MethodPost, "/settings/tokens"), func(r *http.Request) {
		if _, err := rig.a.CreateToken(r, "wrong password", "y", RoleViewer, time.Hour); !errors.Is(err, ErrCredentialPassword) {
			t.Error(err)
		}
	})
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer "+rig.apiToken)
	rig.serve(r, func(r *http.Request) {
		if _, err := rig.a.CreateToken(r, rig.password, "y", RoleViewer, time.Hour); !errors.Is(err, ErrCredentialSession) {
			t.Error("a token made a token", err)
		}
	})

	// It ends on its date.
	now := time.Now()
	rig.a.now = func() time.Time { return now.Add(2 * time.Hour) }
	if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
		t.Fatal("an ended token was accepted:", code)
	}
}

func TestOpenStreamsEndWithTheirToken(t *testing.T) {
	t.Parallel()
	rig := newPeopleRig(t)
	open := func(secret string) (ended chan error) {
		started := make(chan struct{})
		ended = make(chan error, 1)
		refused := make(chan int, 1)
		go func() {
			code := rig.bearer(secret, func(r *http.Request) {
				close(started)
				select {
				case <-r.Context().Done():
					ended <- context.Cause(r.Context())
				case <-time.After(10 * time.Second):
					ended <- nil
				}
			})
			if code != http.StatusOK {
				refused <- code
			}
		}()
		select {
		case <-started:
		case code := <-refused:
			t.Fatal("the stream did not open:", code)
		}
		return ended
	}
	// Admission goes by a clock that stands still, as making a token can take
	// longer than this one lasts. The stream's own end is in real time.
	now := time.Now()
	rig.a.now = func() time.Time { return now }
	expiring, err := rig.create("short", RoleViewer, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-open(expiring); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("open past its end date:", err)
	}
	revoked, err := rig.create("gone", RoleViewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	stream := open(revoked)
	tokens, err := rig.tokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if token.Name == "gone" {
			rig.serve(rig.request(http.MethodPost, "/settings/tokens/revoke"), func(r *http.Request) {
				if err := rig.a.RevokeToken(r, token.ID); err != nil {
					t.Error(err)
				}
			})
		}
	}
	if err := <-stream; !errors.Is(err, context.Canceled) {
		t.Fatal("open after it was revoked:", err)
	}
	if code := rig.bearer(revoked, nil); code != http.StatusUnauthorized {
		t.Fatal("a revoked token was accepted:", code)
	}
}

// A document that cannot be read accepts no personal token and is left as it
// is. The owner's password and API token go on working.
func TestDamagedPeopleDocument(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(path, good string) error{
		"not JSON":      func(p, _ string) error { return os.WriteFile(p, []byte("{"), 0600) },
		"unknown field": func(p, _ string) error { return os.WriteFile(p, []byte(`{"tokens":[],"groups":[]}`), 0600) },
		"unknown role": func(p, good string) error {
			return os.WriteFile(p, []byte(strings.Replace(good, `"viewer"`, `"root"`, 1)), 0600)
		},
		"readable by others": func(p, _ string) error { return os.Chmod(p, 0644) },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPeopleRig(t)
			secret, err := rig.create("ci", RoleViewer, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(rig.dir, peopleFile)
			if err := damage(path, rig.document()); err != nil {
				t.Fatal(err)
			}
			// Changed under a running Brine, it is not written over.
			before := rig.document()
			if _, err := rig.create("more", RoleViewer, time.Hour); !errors.Is(err, ErrTokensUnavailable) {
				t.Fatal("written over a changed document:", err)
			}
			if err := rig.a.EnablePeople(rig.dir); !errors.Is(err, ErrTokensUnavailable) {
				t.Fatal(err)
			}
			if code := rig.bearer(secret, nil); code != http.StatusUnauthorized {
				t.Fatal("accepted from a damaged document:", code)
			}
			if code := rig.bearer(rig.apiToken, nil); code != http.StatusOK {
				t.Fatal("the owner's API token stopped:", code)
			}
			if _, err := rig.create("more", RoleViewer, time.Hour); !errors.Is(err, ErrTokensUnavailable) {
				t.Fatal(err)
			}
			if _, err := rig.tokens(); !errors.Is(err, ErrTokensUnavailable) {
				t.Fatal("a damaged document reads as a list:", err)
			}
			if rig.document() != before {
				t.Fatal("a damaged document was rewritten")
			}
		})
	}
}
