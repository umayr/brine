package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// meetingStops holds each stop back until want of them are under way, or too
// long has passed.
type meetingStops struct {
	*secretSpy
	mu    sync.Mutex
	want  int
	all   chan struct{}
	order []string
}

func (s *meetingStops) StopService(_ context.Context, id string) error {
	s.mu.Lock()
	s.order = append(s.order, id)
	if len(s.order) == s.want {
		close(s.all)
	}
	s.mu.Unlock()
	select {
	case <-s.all:
		return nil
	case <-time.After(5 * time.Second):
		return context.DeadlineExceeded
	}
}

// dill stop stops what nothing else needs side by side, and what that needs
// after it.
func TestStopStopsSideBySide(t *testing.T) {
	s := &meetingStops{secretSpy: newSecretSpy(), want: 3, all: make(chan struct{})}
	cfg := &config.DillConfig{Name: "demo", Engine: "docker", Services: map[string]*config.Service{
		"db": {Image: "image"}, "a": {Image: "image", DependsOn: []string{"db"}}, "b": {Image: "image"}, "c": {Image: "image"}}}
	for _, service := range []string{"db", "a", "b", "c"} {
		s.owned("demo_"+service, service)
		s.statuses["demo_"+service] = &orchestrator.ContainerStatus{State: "running"}
	}
	withTestRuntime(t, s, cfg, func() {
		if _, _, err := captureCommand(t, "", func() error { return runStop(context.Background(), commandOptions{}, nil) }); err != nil {
			t.Fatal(err)
		}
	})
	if len(s.order) != 4 || s.order[3] != "immutable-demo_db" {
		t.Fatal(s.order)
	}
}
