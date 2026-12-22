package main

import (
	"context"
	"errors"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"strings"
	"testing"
)

func TestPrivilegeDeniedBeforeOpen(t *testing.T) {
	cfg := testConfig()
	for _, svc := range cfg.Services {
		svc.Privileged = true
	}
	for _, opts := range []commandOptions{{}, {allowPrivileged: true}, {EngineSocketSet: true}, {allowPrivileged: true, EngineSocketSet: true, operation: &operationState{}}} {
		err := runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) {
			t.Fatal("opened engine")
			return nil, nil
		})
		if !errors.Is(err, orchestrator.ErrPrivilegeDenied) {
			t.Fatalf("got %v", err)
		}
	}
}

func TestDangerousCapabilityDeniedBeforeOpen(t *testing.T) {
	for _, c := range []string{"SYS_ADMIN", "SYS_MODULE", "SYS_RAWIO", "SYS_PTRACE", "BPF", "PERFMON", "MAC_ADMIN", "DAC_READ_SEARCH"} {
		cfg := testConfig()
		for _, svc := range cfg.Services {
			svc.CapAdd = []string{"CHOWN", c}
		}
		for _, opts := range []commandOptions{{}, {allowPrivileged: true}, {EngineSocketSet: true}, {allowPrivileged: true, EngineSocketSet: true, operation: &operationState{}}} {
			err := runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) {
				t.Fatal("opened engine")
				return nil, nil
			})
			if !errors.Is(err, orchestrator.ErrPrivilegeDenied) || !strings.Contains(err.Error(), c) || !strings.Contains(err.Error(), "--allow-privileged") {
				t.Fatalf("%s: got %v", c, err)
			}
		}
	}
}

func TestHostPidModeDeniedBeforeOpen(t *testing.T) {
	cfg := testConfig()
	for _, svc := range cfg.Services {
		svc.PidMode = "host"
	}
	for _, opts := range []commandOptions{{}, {allowPrivileged: true}, {EngineSocketSet: true}, {allowPrivileged: true, EngineSocketSet: true, operation: &operationState{}}} {
		err := runUpConfig(context.Background(), opts, cfg, nil, false, "", func(context.Context, *config.DillConfig) (orchestrator.Engine, error) {
			t.Fatal("opened engine")
			return nil, nil
		})
		if !errors.Is(err, orchestrator.ErrPrivilegeDenied) || !strings.Contains(err.Error(), "pidMode") || !strings.Contains(err.Error(), "--allow-privileged") {
			t.Fatalf("got %v", err)
		}
	}
}

func TestCapDropAndNoNewPrivilegesNeedNoPrivilege(t *testing.T) {
	svc := &config.Service{CapDrop: []string{"ALL"}, NoNewPrivileges: true}
	if svc.RequiresPrivilege() {
		t.Fatal("reducing privileges must not need --allow-privileged")
	}
}
