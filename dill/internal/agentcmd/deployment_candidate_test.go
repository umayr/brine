package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestPrepareCandidatePublishesOnlyReviewedSelection(t *testing.T) {
	for _, variant := range []string{"exact", "changed selection", "stale head", "wrong journal", "wrong ownership", "policy drift", "unavailable stage"} {
		t.Run(variant, func(t *testing.T) {
			history, err := openDeploymentHistory(historyDirectory(t), operation.Digest("fixture target"))
			if err != nil {
				t.Fatal(err)
			}
			defer history.dir.Close()
			prior := seedPreparedPredecessor(t, history)
			candidateDir := historyDirectory(t)
			store, err := prepared.OpenStore(candidateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			manifest := operation.Digest("manifest")
			stage := strings.Repeat("3", 32)
			update := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest("endpoint"), QualifiedIdentityDigest: operation.Digest("daemon")},
				Stack: "demo", NetworkID: strings.Repeat("d", 64), InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"),
				Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: strings.Repeat("c", 64), Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}
			h := &applyEndpoint{history: history, slot: make(chan struct{}, 1), previewEndpoint: previewEndpoint{stages: stageGate(func(ctx context.Context, id, digest string, use func(string) error) error {
				if id != stage || "sha256:"+digest != manifest {
					t.Fatal("candidate was not bound to verified stage")
				}
				if variant == "unavailable stage" {
					return errors.New("stage unavailable")
				}
				return use("/synthetic/stage/main.pkl")
			})}}
			policy := preparedPolicy{target: update.Target, toolchain: operation.Digest("toolchain"), policy: operation.Digest("policy")}
			calls := 0
			p := &preparedApplier{store: store, current: func() (preparedPolicy, error) { return policy, nil }, capture: func(ctx context.Context, path, stack string, owned operation.ManagedExpectation) (prepared.BoundUpdate, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok || path != "/synthetic/stage/main.pkl" || stack != update.Stack || !update.MatchesOwnership(owned) {
					t.Fatal("unbound subprocess inputs")
				}
				if variant == "policy drift" {
					policy.policy = operation.Digest("changed policy")
				}
				out := update
				if variant == "wrong ownership" {
					out.NetworkID = strings.Repeat("e", 64)
				}
				return out, nil
			}}
			selection, predecessor, journal := update.SelectionDigest, prior.RequestID, history.journal
			if variant == "changed selection" {
				selection = operation.Digest("stale selection")
			}
			if variant == "stale head" {
				predecessor = strings.Repeat("e", 32)
			}
			if variant == "wrong journal" {
				journal = strings.Repeat("f", 32)
			}
			review, err := p.prepare(context.Background(), h, journal, update.Stack, stage, strings.TrimPrefix(manifest, "sha256:"), selection, predecessor)
			files, listErr := os.ReadDir(candidateDir)
			if listErr != nil || len(history.rows) != 1 {
				t.Fatal("candidate preparation changed request history or lost storage", listErr)
			}
			if variant != "exact" {
				if err == nil || review.CandidateDigest != "" || len(files) != 0 {
					t.Fatal("unqualified capture published a candidate", err)
				}
				if (variant == "stale head" || variant == "wrong journal" || variant == "unavailable stage") && calls != 0 {
					t.Fatal("capture ran before prerequisite checks")
				}
				return
			}
			if err != nil || calls != 1 || len(files) != 1 || review.Schema != prepared.RecordVersion || review.JournalID != journal || review.PriorRequestID != predecessor || review.TargetDigest != update.Target.QualifiedIdentityDigest || len(review.Actions) != 1 || review.Actions[0].Action != "recreate" {
				t.Fatal("exact candidate was not published", err)
			}
			r, err := store.Read(review.CandidateDigest, time.Now())
			if err != nil || r.Update.SelectionDigest != selection || r.ManifestDigest != manifest || r.StageID != stage || r.PolicyDigest != policy.policy || r.ToolchainDigest != policy.toolchain || r.ExpiresAt.Sub(r.IssuedAt) != preparedReviewLifetime {
				t.Fatal("stored candidate lost exact bindings", err)
			}
			wire, err := json.Marshal(review)
			if err != nil {
				t.Fatal(err)
			}
			for _, excluded := range []string{update.Replacements[0].OldID, update.Replacements[0].ImageID, update.NetworkID, update.InputDigest, policy.policy, stage} {
				if strings.Contains(string(wire), excluded) {
					t.Fatal("review disclosed private execution metadata")
				}
			}
		})
	}
}
