package main

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestUpRejectsDeclaredSecretsBeforeEngine(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Name: "demo", Engine: "docker", Secrets: []config.SecretRequirement{{Name: "db"}}, Services: map[string]*config.Service{"app": {Image: "alpine", Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 256}}}}}
	opened := false
	opts := secretOptions()
	err := runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) { opened = true; return nil, nil })
	if !errors.Is(err, config.ErrSecretUnavailable) || opened {
		t.Fatalf("err=%v opened=%v", err, opened)
	}
}
