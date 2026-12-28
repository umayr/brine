package git

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

type fakePullRunner struct {
	changed   bool
	pullErr   error
	ref       string
	refErr    error
	refCalled bool
}

func (r *fakePullRunner) CheckBranch(context.Context, string, string) error { return nil }
func (r *fakePullRunner) Pull(context.Context, string) (bool, error)        { return r.changed, r.pullErr }
func (r *fakePullRunner) ShortRef(context.Context, string) (string, error) {
	r.refCalled = true
	return r.ref, r.refErr
}

type fakePullStatus struct {
	name, commit, syncErr string
	at                    time.Time
	err                   error
	by                    []string
}

func (s *fakePullStatus) UpdateGitStatus(id store.StackID, commit, syncErr string, at time.Time) error {
	s.name, s.commit, s.syncErr, s.at = string(id), commit, syncErr, at
	return s.err
}

func (s *fakePullStatus) RecordChange(_ store.StackID, by string) error {
	s.by = append(s.by, by)
	return nil
}

func TestPullAndRecord(t *testing.T) {
	pullErr := errors.New("pull failed")
	for _, tc := range []struct {
		name                    string
		runner                  fakePullRunner
		statusErr               error
		wantChanged             bool
		wantCommit, wantSyncErr string
		wantErr                 error
		wantRef                 bool
	}{
		{name: "changed", runner: fakePullRunner{changed: true, ref: "abc"}, wantChanged: true, wantCommit: "abc", wantRef: true},
		{name: "unchanged", runner: fakePullRunner{ref: "abc"}, wantCommit: "abc", wantRef: true},
		{name: "pull failure", runner: fakePullRunner{pullErr: pullErr}, wantErr: pullErr, wantSyncErr: "pull failed"},
		{name: "ref unavailable", runner: fakePullRunner{changed: true, refErr: errors.New("unavailable")}, wantChanged: true, wantRef: true},
		{name: "status unavailable", runner: fakePullRunner{changed: true, ref: "abc"}, statusErr: errors.New("unavailable"), wantChanged: true, wantCommit: "abc", wantRef: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := &fakePullStatus{err: tc.statusErr}
			before := time.Now()
			changed, commit, err := PullAndRecord(context.Background(), &tc.runner, status, "demo", "/repo", &store.GitSource{Branch: "main"})
			if changed != tc.wantChanged || commit != tc.wantCommit || !errors.Is(err, tc.wantErr) || tc.runner.refCalled != tc.wantRef {
				t.Fatalf("result changed=%v commit=%q err=%v refCalled=%v", changed, commit, err, tc.runner.refCalled)
			}
			// A pull by Brine adds nobody, and a pull that changed nothing says nothing.
			for _, by := range status.by {
				if by != "" {
					t.Fatalf("source recorded: %q", status.by)
				}
			}
			if status.name != "demo" || status.commit != tc.wantCommit || status.syncErr != tc.wantSyncErr || status.at.Before(before) || status.at.After(time.Now()) {
				t.Fatalf("status: %+v", status)
			}
		})
	}
}

// A pull a person asked for adds them to those who changed the files, and a pull
// by Brine takes nobody away.
func TestAPullIsRecordedOnlyAsThePersonsWhoAskedForIt(t *testing.T) {
	var person context.Context
	var none *auth.Authenticator // no sign-in: whoever is here is the local owner
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/", nil)
	r.RemoteAddr = "127.0.0.1:1"
	none.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { person = r.Context() })).ServeHTTP(httptest.NewRecorder(), r)
	status := &fakePullStatus{}
	for _, ctx := range []context.Context{person, context.Background()} {
		if _, _, err := PullAndRecord(ctx, &fakePullRunner{changed: true, ref: "abc"}, status, "web", "/repo", &store.GitSource{Branch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := slices.DeleteFunc(status.by, func(by string) bool { return by == "" }); !slices.Equal(got, []string{auth.LocalOwner}) {
		t.Fatalf("recorded %q", got)
	}
}
