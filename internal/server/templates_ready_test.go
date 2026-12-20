package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// The page templates are parsed when the server is built, before the first
// request, so no request spends its deadline or a shutdown's grace parsing them.
func TestTemplatesAreReadyBeforeTheFirstRequest(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), nil, nil, nil, nil)
	if s.templatesErr != nil || !s.web.TemplatesReady() {
		t.Fatalf("templates not ready: err=%v ready=%v", s.templatesErr, s.web.TemplatesReady())
	}
}

// Dev mode reads templates again on every request, as before.
func TestDevModeDoesNotCacheTemplates(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Dev = true
	s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), nil, nil, nil, nil)
	if s.templatesErr != nil || s.web.TemplatesReady() {
		t.Fatalf("dev mode: err=%v ready=%v", s.templatesErr, s.web.TemplatesReady())
	}
}

// A server whose templates did not parse does not start.
func TestRunRefusesTemplatesThatDidNotParse(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), nil, nil, nil, nil)
	s.templatesErr = errors.New("template: page.html:1: unexpected EOF")
	err := s.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "parse page templates") {
		t.Fatalf("run: %v", err)
	}
}

// A stopping server runs its drain first, before HTTP shuts down, and returns
// once the drain has.
func TestRunDrainsBeforeHTTPShutsDown(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Bind, cfg.Port = "127.0.0.1", "0"
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), st, nil, nil, nil)
	release := make(chan struct{})
	drained := make(chan struct{})
	s.SetShutdownDrain(func() time.Time { close(drained); <-release; return time.Now().Add(time.Second) })
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx) }()
	stop()
	select {
	case <-drained:
	case err := <-ran:
		t.Fatalf("run returned without draining: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the drain was not called")
	}
	select {
	case err := <-ran:
		t.Fatalf("run returned while draining: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after the drain")
	}
}

// The workers are waited for only until the deadline the drain gave, and not
// at all by a Brine without its own agent, so a stuck worker never holds the
// stop past it.
func TestRunWaitsForWorkersOnlyUntilTheDrainsDeadline(t *testing.T) {
	for name, drain := range map[string]func() time.Time{
		"deadline passed": func() time.Time { return time.Now().Add(-time.Second) },
		"no drain":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.DataDir = t.TempDir()
			cfg.Bind, cfg.Port = "127.0.0.1", "0"
			st, err := store.NewFSStore(cfg.DataDir)
			if err != nil {
				t.Fatal(err)
			}
			s := New(cfg, agent.NewLocalAgent(nil, dill.New("dill")), st, nil, nil, nil)
			if drain != nil {
				s.SetShutdownDrain(drain)
			}
			s.stopping = []stoppingWorker{{"a stuck worker", make(chan struct{})}}
			ctx, stop := context.WithCancel(context.Background())
			ran := make(chan error, 1)
			go func() { ran <- s.Run(ctx) }()
			stop()
			select {
			case err := <-ran:
				if err != nil {
					t.Fatalf("run: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("run waited for the stuck worker")
			}
		})
	}
}
