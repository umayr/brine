package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestSavedUpdateUsesExistingGuardsWithoutSourceOrEngineWrites(t *testing.T) {
	for _, scenario := range []string{"exact", "changed image", "stale journal ownership", "privileged old workload"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCoordinatedDocker(t, true)
			useSyntheticConfig(t, syntheticConfig())
			configLoader = func(context.Context, string) (*config.DillConfig, error) {
				t.Error("saved update loaded source")
				return nil, errors.New("source loading forbidden")
			}
			name, stack, id, network := "app_web", "app", strings.Repeat("a", 64), strings.Repeat("e", 64)
			ref := "docker.io/library/alpine@sha256:" + strings.Repeat("1", 64)
			f.mu.Lock()
			f.preparedRepo = ref
			f.preparedNetworkRead = func() {}
			if scenario == "privileged old workload" {
				f.liveHost = map[string]any{"Privileged": true}
			}
			f.mu.Unlock()
			identity, err := coordination.DockerIdentity(syntheticDaemon)
			if err != nil {
				t.Fatal(err)
			}
			saved := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest(f.socket), QualifiedIdentityDigest: "sha256:" + identity}, Stack: stack, NetworkID: network,
				InputDigest: operation.Digest("saved input"), SelectionDigest: operation.Digest("saved selection"), Replacements: []prepared.Replacement{{Service: "web", ContainerName: name, OldID: id, Image: ref, ImageID: "sha256:" + strings.Repeat("c", 64)}}}
			owned := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: name, ID: id}, {Kind: "network", Name: stack, ID: network}}}
			if scenario == "stale journal ownership" {
				owned.Resources[0].ID = strings.Repeat("b", 64)
			}
			if scenario == "changed image" {
				saved.Replacements[0].ImageID = "sha256:" + strings.Repeat("d", 64)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			state, err := openSavedUpdateGuard(ctx, f.socket, syntheticDaemon, f.stateDir, saved, owned)
			if scenario == "exact" {
				if err != nil || state == nil || state.coordination.session == nil {
					t.Fatal("exact saved update did not reach guarded boundary", err)
				}
				c := state.coordination
				if err := errors.Join(state.releaseEngine(), c.closeTransport(), c.session.Finish("succeeded", "none"), c.close()); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || state != nil {
				t.Fatal("unsafe saved update reached guarded boundary", err)
			}
			files, err := filepath.Glob(filepath.Join(f.stateDir, "*.result"))
			if err != nil || len(files) != 1 {
				t.Fatal("missing coordination result", err)
			}
			data, err := os.ReadFile(files[0])
			var row coordination.Record
			wantOutcome := "failed"
			if scenario == "exact" {
				wantOutcome = "succeeded"
			}
			if err != nil || json.Unmarshal(data, &row) != nil || row.State != "terminal" || row.Outcome != wantOutcome || row.Effects != "none" {
				t.Fatal("incorrect coordination outcome", err)
			}
			result, resultErr := os.Stat(files[0])
			commit, commitErr := os.Stat(filepath.Join(f.stateDir, row.OperationID+".commit"))
			if resultErr != nil || commitErr != nil || !os.SameFile(result, commit) {
				t.Fatal("coordination result was not committed", resultErr, commitErr)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.connections != 1 || f.writes != 0 {
				t.Fatalf("unexpected write or ambient connection: %d %d", f.connections, f.writes)
			}
		})
	}
}
