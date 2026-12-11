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
