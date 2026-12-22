package agentcmd

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestPreparedApplyUsesOriginalDurableRequest(t *testing.T) {
	for _, variant := range []string{"complete", "unknown outcome", "wrong receipt ownership", "policy changed under lock", "stage unavailable", "no admission", "uncertain journal save"} {
		t.Run(variant, func(t *testing.T) {
			path, target := historyDirectory(t), operation.Digest("prepared agent target")
			history, err := openDeploymentHistory(path, target)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { history.dir.Close() }()
			previous := seedPreparedPredecessor(t, history)
			store, err := prepared.OpenStore(historyDirectory(t))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			now := time.Now()
			record := prepared.Record{Version: prepared.RecordVersion, JournalID: history.journal, PriorRequestID: previous.RequestID, StageID: strings.Repeat("3", 32),
				ManifestDigest: operation.Digest("synthetic manifest"), ToolchainDigest: operation.Digest("synthetic toolchain"), PolicyDigest: operation.Digest("synthetic policy"), IssuedAt: now, ExpiresAt: now.Add(time.Minute),
				Update: prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest("socket"), QualifiedIdentityDigest: operation.Digest("daemon")}, Stack: "demo", NetworkID: strings.Repeat("d", 64),
					InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"), Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: strings.Repeat("c", 64), Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}}
			candidate, err := store.Publish(record, now)
			if err != nil {
				t.Fatal(err)
			}
			request := strings.Repeat("4", 32)
			endpoint := &applyEndpoint{history: history, slot: make(chan struct{}, 1), previewEndpoint: previewEndpoint{stages: stageGate(func(ctx context.Context, id, digest string, use func(string) error) error {
				if id != record.StageID || "sha256:"+digest != record.ManifestDigest {
					t.Fatal("stage digest differed")
				}
				if variant == "stage unavailable" {
					return errors.New("unavailable")
				}
				return use("/not-for-the-executor/main.pkl")
			})}}
			policy := preparedPolicy{target: record.Update.Target, toolchain: record.ToolchainDigest, policy: record.PolicyDigest}
			var executions, effects int
			p := &preparedApplier{store: store, current: func() (preparedPolicy, error) { return policy, nil }, execute: func(verify, execute context.Context, _, _, _ string, update prepared.BoundUpdate, owned operation.ManagedExpectation, admit func() error) (*operation.Result, error) {
				executions++
				if !owned.Valid() || owned.Resources[0].ID != update.Replacements[0].OldID || update.Target != record.Update.Target {
					t.Fatal("unexpected execution binding")
				}
				if variant == "no admission" {
					return &operation.Result{Outcome: "succeeded"}, nil
				}
				if variant == "policy changed under lock" {
					policy.policy = operation.Digest("new policy")
				}
				if variant == "uncertain journal save" {
					locked := history.dir
					invalid, e := os.Open(path)
					if e != nil {
						t.Fatal(e)
					}
					if e = invalid.Close(); e != nil {
						t.Fatal(e)
					}
					history.dir = invalid
					defer func() { history.dir = locked }()
				}
				if err := admit(); err != nil {
					return nil, err
				}
				status, ok := history.status(request)
				if !ok || status.State != "running" || history.rows[1].CandidateDigest != candidate {
					t.Fatal("callback succeeded before original durable admission")
				}
				effects++
				if variant == "unknown outcome" {
					return nil, errors.New("ambiguous after effect")
				}
				newOwned := append([]operation.ManagedResource{}, owned.Resources...)
				newOwned[0].ID = strings.Repeat("e", 64)
				if variant == "wrong receipt ownership" {
					newOwned[0].Name = "different-service"
				}
				return &operation.Result{Version: operation.Version, Operation: "up", OperationID: "op_" + strings.Repeat("a", 32), Stack: update.Stack,
					Target: &operation.Target{Engine: update.Target.Engine, EndpointDigest: update.Target.EndpointDigest, QualifiedIdentityDigest: update.Target.QualifiedIdentityDigest}, Outcome: "succeeded", Effects: "complete", ManagedResources: &newOwned}, nil
			}}
			status, err := p.run(context.Background(), endpoint, candidate, request)
			wantEffects, wantState := 1, "unknown"
			switch variant {
			case "complete":
				wantState = "succeeded"
			case "unknown outcome", "wrong receipt ownership":
			case "uncertain journal save":
				wantEffects = 0
				if !errors.Is(err, errPreparedAdmissionUncertain) || status.RequestID != "" {
					t.Fatal("lost admission ambiguity", status, err)
				}
			default:
				wantEffects, wantState = 0, ""
				if !errors.Is(err, errOperationConflict) || status.RequestID != "" {
					t.Fatal("unsafe result was exposed", status, err)
				}
			}
			if effects != wantEffects || variant == "stage unavailable" && executions != 0 {
				t.Fatal("unexpected execution", effects, executions)
			}
			if wantEffects == 1 && (err != nil || status.State != wantState || status.RequestID != request) {
				t.Fatal("wrong immediate exact status", status, err)
			}
			if err := history.dir.Close(); err != nil {
				t.Fatal(err)
			}
			history, err = openDeploymentHistory(path, target, true)
			if err != nil {
				t.Fatal(err)
			}
			endpoint.history = history
			looked, found := history.status(request)
			if found != (wantState != "") || looked.State != wantState {
				t.Fatal("wrong recovered exact status", looked, found)
			}
			if wantState != "" {
				if _, err := p.run(context.Background(), endpoint, candidate, strings.Repeat("5", 32)); !errors.Is(err, errOperationConflict) {
					t.Fatal("candidate replayed after reopen", err)
				}
			}
			if effects != wantEffects {
				t.Fatal("reconciliation triggered a replay")
			}
		})
	}
}
