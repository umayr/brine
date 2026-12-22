package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestSavedUpdateExecutesOnlyAfterLockedAdmission(t *testing.T) {
	for _, scenario := range []string{"exact", "rejected probe", "uncertain admission", "stop response lost", "contradictory receipt", "terminal commit failed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCoordinatedDocker(t, true)
			useSyntheticConfig(t, syntheticConfig())
			configLoader = func(context.Context, string) (*config.DillConfig, error) {
				t.Error("apply loaded source")
				return nil, errors.New("forbidden")
			}
			ref := "docker.io/library/alpine@sha256:" + strings.Repeat("1", 64)
			oldID, newID, network, img := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("e", 64), "sha256:"+strings.Repeat("c", 64)
			f.mu.Lock()
			f.preparedRepo, f.preparedNewID, f.preparedNetworkRead = ref, newID, func() {}
			f.dropWrites = scenario == "stop response lost"
			f.failTerminal = scenario == "terminal commit failed"
			f.rejectProbe = scenario == "rejected probe"
			if scenario == "contradictory receipt" {
				f.preparedNewID = oldID
			}
			f.mu.Unlock()
			targetID, err := coordination.DockerIdentity(syntheticDaemon)
			if err != nil {
				t.Fatal(err)
			}
			saved := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest(f.socket), QualifiedIdentityDigest: "sha256:" + targetID}, Stack: "app", NetworkID: network,
				InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"), Replacements: []prepared.Replacement{{Service: "web", ContainerName: "app_web", OldID: oldID, Image: ref, ImageID: img}}}
			owned := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "app_web", ID: oldID}, {Kind: "network", Name: "app", ID: network}}}
			verify, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			execute, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			calls := 0
			uncertain := errors.New("admission could be durable")
			result, err := executeSavedUpdate(verify, execute, f.socket, syntheticDaemon, f.stateDir, saved, owned, func() error {
				calls++
				f.mu.Lock()
				defer f.mu.Unlock()
				if f.writes != 0 || f.connections != 1 {
					t.Error("write or redial before admission")
				}
				if !slices.Equal(f.probes, []string{"create", "remove"}) {
					t.Error("replacement was not probed and cleaned before admission", f.probes)
				}
				files, e := filepath.Glob(filepath.Join(f.stateDir, "*.json"))
				if e != nil || len(files) < 3 {
					t.Error("admission outside an established coordination session")
				}
				for _, file := range files {
					b, e := os.ReadFile(file)
					var row coordination.Record
					if e != nil || json.Unmarshal(b, &row) != nil || row.State != "in_progress" {
						t.Error("coordination head was not in progress")
					}
				}
				if scenario == "uncertain admission" {
					return uncertain
				}
				// Observer cancellation after admission does not cancel execution.
				cancel()
				// The admission callback cannot replace the actions already checked.
				saved.Replacements[0].OldID = strings.Repeat("9", 64)
				return nil
			})
			// A rejected probe is never admitted to the journal.
			wantCalls := 1
			if scenario == "rejected probe" {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Fatal("unexpected admissions", calls, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			want := []string{"POST /containers/" + oldID + "/stop", "DELETE /containers/" + oldID, "POST /containers/create", "POST /containers/" + f.preparedNewID + "/start"}
			switch scenario {
			case "rejected probe":
				var rejected *orchestrator.ProbeError
				if !errors.As(err, &rejected) || rejected.Field != "its container options" && rejected.Field != "mounts" || result != nil {
					t.Fatal("probe rejection was not reported", result, err)
				}
				if strings.Contains(err.Error(), "/private/synthetic") {
					t.Fatal("probe error carries a value", err)
				}
				want = nil
			case "uncertain admission":
				if !errors.Is(err, uncertain) || result != nil {
					t.Fatal("ambiguous admission was not preserved", err)
				}
				want = nil
			case "exact":
				if err != nil || result == nil || result.Outcome != "succeeded" || result.Effects != "complete" || result.ManagedResources == nil || len(*result.ManagedResources) != 2 || (*result.ManagedResources)[0].ID != newID || (*result.ManagedResources)[1].ID != network || f.liveImageID != img {
					t.Fatal("did not prove complete exact update", result, err)
				}
			default:
				if err != nil || result == nil || result.Outcome != "unknown" || result.Effects != "unknown" || result.ManagedResources != nil {
					t.Fatal("uncertain effects were reported as success", result, err)
				}
				if scenario == "stop response lost" {
					want = want[:1]
				}
			}
			if !slices.Equal(f.preparedWrites, want) || f.connections != 1 || f.uncoordinatedWrite {
				t.Fatalf("unexpected write sequence or coordination: %v", f.preparedWrites)
			}
		})
	}
}
