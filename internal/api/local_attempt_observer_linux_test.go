//go:build linux

package api

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/localattempts"
)

func attemptStore(t *testing.T) (string, *localattempts.Store) {
	t.Helper()
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME not set")
	}
	dir, err := os.MkdirTemp(home, ".attempt-observer-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := localattempts.Initialize(dir); err != nil {
		t.Fatal(err)
	}
	s, err := localattempts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, s
}

func TestLocalAttemptOutcomeMapping(t *testing.T) {
	now := time.Now().UTC()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want localattempts.State
	}{
		"returned":          {context.Background(), nil, localattempts.ReturnedOK},
		"error":             {context.Background(), errors.New("synthetic failure"), localattempts.ReturnedError},
		"process unknown":   {context.Background(), dill.ErrProcessUnknown, localattempts.Unknown},
		"deadline":          {context.Background(), context.DeadlineExceeded, localattempts.Unknown},
		"context cancelled": {cancelled, nil, localattempts.Unknown},
	} {
		t.Run(name, func(t *testing.T) {
			_, s := attemptStore(t)
			defer s.Close()
			o := &localAttemptObserver{ctx: tc.ctx, store: s, input: localattempts.Input{Stack: "demo", Actor: "operator", Source: "workspace", Action: "deploy", TargetDigest: strings.Repeat("a", 64), RegisteredAt: now, SourceUpdatedAt: now}}
			if err := o.Started(); err != nil {
				t.Fatal(err)
			}
			o.Finished(tc.err)
			rs, err := s.List("demo", now)
			if err != nil || len(rs) != 1 || rs[0].State != tc.want {
				t.Fatalf("got %v %v, want %s", rs, err, tc.want)
			}
		})
	}
}

// A launch whose result was never recorded (Brine restarted) stays pending; the
// history page renders pending as unknown and nothing retries it.
func TestLocalAttemptInterruptedStaysPendingAcrossRestart(t *testing.T) {
	dir, s := attemptStore(t)
	now := time.Now().UTC()
	o := &localAttemptObserver{ctx: context.Background(), store: s, input: localattempts.Input{Stack: "demo", Actor: "operator", Source: "workspace", Action: "deploy", TargetDigest: strings.Repeat("a", 64), RegisteredAt: now, SourceUpdatedAt: now}}
	if err := o.Started(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := localattempts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rs, err := s.List("demo", now)
	if err != nil || len(rs) != 1 || rs[0].State != localattempts.Pending || !rs[0].FinishedAt.IsZero() {
		t.Fatalf("interrupted attempt: %v %v", rs, err)
	}
}

// The observer records the revision at Begin and maps Dill's result for the
// deployed-revision marker: only a clean return advances it.
func TestLocalAttemptRevisionAndMarkerOutcomes(t *testing.T) {
	now := time.Now().UTC()
	revNew, revOld := strings.Repeat("b", 64), strings.Repeat("a", 64)
	for name, tc := range map[string]struct {
		err      error
		state    localattempts.State
		deployed localattempts.DeployedState
		revision string
	}{
		"returned ok":   {nil, localattempts.ReturnedOK, localattempts.DeployedRevision, revNew},
		"returned err":  {errors.New("synthetic"), localattempts.ReturnedError, localattempts.DeployedRevision, revOld},
		"unknown":       {dill.ErrProcessUnknown, localattempts.Unknown, localattempts.DeployedUnknown, ""},
		"deadline lost": {context.DeadlineExceeded, localattempts.Unknown, localattempts.DeployedUnknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, s := attemptStore(t)
			defer s.Close()
			in := localattempts.Input{Stack: "demo", Actor: "operator", Source: "workspace", Action: "deploy", TargetDigest: strings.Repeat("a", 64), RegisteredAt: now, SourceUpdatedAt: now, SourceRevision: revOld}
			first := &localAttemptObserver{ctx: context.Background(), store: s, input: in}
			if first.Started() != nil {
				t.Fatal("start")
			}
			first.Finished(nil)
			in.SourceRevision = revNew
			o := &localAttemptObserver{ctx: context.Background(), store: s, input: in}
			if err := o.Started(); err != nil {
				t.Fatal(err)
			}
			rs, _ := s.List("demo", now)
			if rs[0].Input.SourceRevision != revNew || rs[0].State != localattempts.Pending {
				t.Fatalf("revision must be recorded at Begin: %+v", rs[0])
			}
			o.Finished(tc.err)
			rs, _ = s.List("demo", now)
			if rs[0].State != tc.state {
				t.Fatalf("state %s, want %s", rs[0].State, tc.state)
			}
			got := localattempts.DeriveDeployed(rs, now.Add(time.Minute), 15*time.Minute)
			if got.State != tc.deployed || got.Revision != tc.revision {
				t.Fatalf("marker %+v, want %s %q", got, tc.deployed, tc.revision)
			}
		})
	}
}

// At capacity the launch is refused and the marker stays where it was.
func TestLocalAttemptAtCapacityDoesNotAdvanceMarker(t *testing.T) {
	_, s := attemptStore(t)
	defer s.Close()
	now := time.Now().UTC()
	rev := strings.Repeat("a", 64)
	in := localattempts.Input{Stack: "demo", Actor: "operator", Source: "workspace", Action: "deploy", TargetDigest: strings.Repeat("a", 64), RegisteredAt: now, SourceUpdatedAt: now, SourceRevision: rev}
	first := &localAttemptObserver{ctx: context.Background(), store: s, input: in}
	if first.Started() != nil {
		t.Fatal("start")
	}
	first.Finished(nil)
	filler := in
	filler.Stack, filler.Action, filler.SourceRevision = "other", "restart", ""
	for {
		if _, err := s.Begin(filler, now); err != nil {
			if !errors.Is(err, localattempts.ErrCapacity) {
				t.Fatal(err)
			}
			break
		}
	}
	in.SourceRevision = strings.Repeat("b", 64)
	o := &localAttemptObserver{ctx: context.Background(), store: s, input: in}
	if err := o.Started(); !errors.Is(err, localattempts.ErrCapacity) {
		t.Fatalf("Started = %v, want capacity refusal", err)
	}
	rs, _ := s.List("demo", now)
	got := localattempts.DeriveDeployed(rs, now, 15*time.Minute)
	if len(rs) != 1 || got.State != localattempts.DeployedRevision || got.Revision != rev {
		t.Fatalf("marker moved: %d records, %+v", len(rs), got)
	}
}
