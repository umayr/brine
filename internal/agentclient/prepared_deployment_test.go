package agentclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixturePreparedReview(now time.Time) PreparedReview {
	digest := func(s string) string { return "sha256:" + strings.Repeat(s, 64) }
	return PreparedReview{Schema: preparedReviewSchema, CandidateDigest: digest("a"), TargetDigest: digest("b"), JournalID: strings.Repeat("c", 32), Stack: "demo", PriorRequestID: strings.Repeat("d", 32), ExpiresAt: now.Add(4 * time.Minute),
		Actions: []PreparedReviewAction{{Service: "api", Action: "recreate", Image: "docker.io/library/alpine@" + digest("e")}, {Service: "web", Action: "recreate", Image: "docker.io/library/alpine@" + digest("f")}}}
}

func TestDecodePreparedReviewBindsExactDisplayEvidence(t *testing.T) {
	now := time.Now().UTC()
	want := fixturePreparedReview(now)
	encode := func(r PreparedReview) string {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	body := encode(want)
	for _, test := range []struct {
		name, body string
		now        time.Time
		ok         bool
	}{
		{"exact", body, now, true},
		{"target mismatch", strings.Replace(body, want.TargetDigest, want.CandidateDigest, 1), now, false},
		{"journal mismatch", strings.Replace(body, want.JournalID, strings.Repeat("e", 32), 1), now, false},
		{"predecessor mismatch", strings.Replace(body, want.PriorRequestID, strings.Repeat("f", 32), 1), now, false},
		{"stack mismatch", strings.Replace(body, `"demo"`, `"elsewhere"`, 1), now, false},
		{"expired", body, want.ExpiresAt, false},
		{"future beyond bound", body, now.Add(-time.Hour), false},
		{"private field", strings.TrimSuffix(body, "}") + `,"imageId":"private"}`, now, false},
		{"case alias", strings.Replace(body, `"journalId"`, `"JournalID"`, 1), now, false},
		{"duplicate field", strings.TrimSuffix(body, "}") + `,"stack":"demo"}`, now, false},
		{"missing action field", strings.Replace(body, `"action":"recreate",`, "", 1), now, false},
		{"unsupported action", strings.Replace(body, `"recreate"`, `"remove"`, 1), now, false},
		{"unqualified image", strings.Replace(body, want.Actions[0].Image, "alpine:latest", 1), now, false},
		{"unsorted actions", strings.Replace(body, `"service":"api"`, `"service":"z"`, 1), now, false},
		{"duplicate service", strings.Replace(body, `"service":"api"`, `"service":"web"`, 1), now, false},
		{"trailing body", body + `{}`, now, false},
		{"excess bytes", body + strings.Repeat(" ", preparedReviewLimit), now, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodePreparedReview([]byte(test.body), want.TargetDigest, want.JournalID, want.Stack, want.PriorRequestID, test.now)
			if test.ok {
				if err != nil || got.CandidateDigest != want.CandidateDigest || len(got.Actions) != 2 {
					t.Fatal("exact review not decoded", err)
				}
			} else if err != ErrProtocol || got.CandidateDigest != "" {
				t.Fatal("invalid review accepted", err)
			}
		})
	}
}

func TestPreparedDeploymentNeverUsesMonitorOrFallsBack(t *testing.T) {
	review := fixturePreparedReview(time.Now().UTC())
	// Dill's native target digest for the signed fixture daemon ID "daemon".
	review.TargetDigest = "sha256:093f5f0f9a9318dfa987ca3f3436eaf3263759c61f5de048797e107124efe187"
	selection := PreparedSelection{StageID: strings.Repeat("1", 32), ManifestSHA256: strings.Repeat("2", 64), Stack: review.Stack, SelectionDigest: "sha256:" + strings.Repeat("3", 64), PriorRequestID: review.PriorRequestID, JournalID: review.JournalID, TargetDigest: review.TargetDigest}
	id := strings.Repeat("4", 32)
	var prepares, applies, lookups, probes atomic.Int32
	var capabilityCase atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/capabilities" {
			probes.Add(1)
			if r.Header.Get("Authorization") != "Bearer synthetic-monitor" || r.Header.Get(journalHeader) != "" {
				t.Error("capability probe leaked deploy custody or journal")
			}
			w.Header().Set("Content-Type", "application/json")
			grants := `["candidate-apply","candidate-prepare","status"]`
			switch capabilityCase.Load() {
			case 1:
				grants = `["checked-apply","preview","status"]`
			case 2:
				grants = `["candidate-apply","candidate-prepare"]`
			case 3:
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = fmt.Fprintf(w, `{"schema":"dill.agent.capabilities.v1","monitor":["capabilities","session"],"deployment_grants":%s}`, grants)
			return
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-deploy" || len(r.Header.Values(journalHeader)) != 1 || r.Header.Get(journalHeader) != review.JournalID {
			t.Error("prepared request used wrong credential or journal")
		}
		w.Header().Set(journalHeader, review.JournalID)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST " + preparedCandidatesPath:
			prepares.Add(1)
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 5 || body["stageId"] != selection.StageID || body["manifestSha256"] != selection.ManifestSHA256 || body["priorRequestId"] != selection.PriorRequestID || body["selectionDigest"] != selection.SelectionDigest || body["stack"] != selection.Stack {
				t.Error("prepare request changed reviewed scope")
			}
			_ = json.NewEncoder(w).Encode(review)
		case "POST " + preparedApplyPath:
			applies.Add(1)
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["requestId"] != id || body["candidateDigest"] != review.CandidateDigest || body["confirm"] != "apply-reviewed-candidate" {
				t.Error("apply request changed reviewed scope")
			}
			w.WriteHeader(503)
		case "GET /v1/deploy/operations/" + id:
			lookups.Add(1)
			_, _ = fmt.Fprintf(w, `{"requestId":%q,"stack":%q,"state":"unknown","effects":"unknown"}`, id, review.Stack)
		default:
			t.Errorf("unexpected fallback %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
	c.bearer = "synthetic-monitor"
	c.epochCtx = context.Background()
	ctx := context.Background()
	if _, err := c.PrepareCandidate(ctx, testEpoch, selection); err != ErrProtocol {
		t.Fatal("monitor-only prepare accepted", err)
	}
	if _, err := c.ApplyPreparedCandidate(ctx, testEpoch, review, id); err != ErrProtocol {
		t.Fatal("monitor-only apply accepted", err)
	}
	c.deployBearer = "synthetic-deploy"
	for _, target := range []struct{ engine, daemon string }{{"docker", "different-daemon"}, {"docker", ""}, {"podman", "daemon"}} {
		c.binding.EngineKind, c.binding.DaemonID = target.engine, target.daemon
		if _, err := c.PrepareCandidate(ctx, testEpoch, selection); err != ErrProtocol {
			t.Fatal("prepare accepted an unbound target", err)
		}
		if _, err := c.ApplyPreparedCandidate(ctx, testEpoch, review, id); err != ErrProtocol {
			t.Fatal("apply accepted an unbound target", err)
		}
	}
	c.binding.EngineKind, c.binding.DaemonID = "docker", "daemon"
	for i, want := range []error{ErrPreparedUnsupported, ErrPreparedUnsupported, ErrProtocol} {
		capabilityCase.Store(int32(i + 1))
		if _, err := c.PrepareCandidate(ctx, testEpoch, selection); err != want || prepares.Load() != 0 {
			t.Fatal("prepare proceeded without authenticated preparation, apply and recovery metadata", err)
		}
	}
	capabilityCase.Store(0)
	got, err := c.PrepareCandidate(ctx, testEpoch, selection)
	if err != nil || got.CandidateDigest != review.CandidateDigest {
		t.Fatal("exact review unavailable", err)
	}
	if _, err := c.ApplyPreparedCandidate(ctx, testEpoch, got, id); err != ErrDeploymentUnknown {
		t.Fatal("503 lost the original request uncertainty", err)
	}
	status, err := c.JournalDeploymentStatus(ctx, testEpoch, id, review.Stack, review.JournalID)
	if err != nil || status.RequestID != id || status.State != "unknown" || prepares.Load() != 1 || applies.Load() != 1 || lookups.Load() != 1 || probes.Load() != 4 {
		t.Fatal("wrong request sequence or recovery result", status, err)
	}
}
