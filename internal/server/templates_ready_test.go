package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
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
