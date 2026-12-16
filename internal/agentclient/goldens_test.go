package agentclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/brokerwire"
	"github.com/umayr/brine/internal/dillserve"
)

// Brine has no dill.operation/1 decoder. An agent answering with one of those
// results, even a successful one, must be refused on every route.
func TestGoldenOperationResultsRefusedFromAgent(t *testing.T) {
	paths, err := filepath.Glob("../dill/testdata/dill-0.22.0/operation/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", err)
	}
	inputs := map[string][]byte{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Expected json.RawMessage `json:"expected"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(path, err)
		}
		if fixture.Expected != nil {
			raw = fixture.Expected
		}
		inputs[filepath.Base(path)] = raw
	}
	inputs["synthetic future version"] = bytes.Replace(inputs["success.json"], []byte("dill.operation/1"), []byte("dill.operation/999"), 1)

	id := strings.Repeat("a", 32)
	for name, body := range inputs {
		calls := 0
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Content-Type", "application/json")
			w.Write(body)
		})
		c.bearer, c.deployBearer, c.epochCtx = "monitor", "deploy", context.Background()
		ctx := context.Background()
		for route, call := range map[string]func() error{
			"deployment status":  func() error { _, err := c.DeploymentStatus(ctx, testEpoch, id); return err },
			"deployment journal": func() error { _, err := c.DeploymentJournal(ctx, testEpoch); return err },
			"deployment preview": func() error { _, err := c.PreviewDeployment(ctx, testEpoch, id, id+id, "app"); return err },
			"removal preview":    func() error { _, err := c.PreviewRemoval(ctx, testEpoch, "app"); return err },
			"snapshot catalog":   func() error { _, err := c.Snapshot(ctx, testEpoch, id); return err },
			"capabilities":       func() error { _, err := c.Capabilities(ctx, testEpoch); return err },
		} {
			before := calls
			if err := call(); err == nil {
				t.Error(name, "accepted as", route)
			}
			if calls != before+1 {
				t.Error(name, route, "never reached the agent")
			}
		}

		if _, err := dillserve.StageRequest(ctx, "http://agent", []byte("{}"), func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
		}); err == nil {
			t.Error(name, "accepted as staged")
		}
		if _, err := parseEnvelope(body, id, http.StatusOK); err == nil {
			t.Error(name, "accepted as read envelope")
		}
		if _, err := parseContainerMetrics(body, id, id+id); err == nil {
			t.Error(name, "accepted as container metrics")
		}
		if _, err := parseContainerMemory(body, id, id+id); err == nil {
			t.Error(name, "accepted as container memory")
		}
		if _, err := decodeBrokerStatus(body, id, brokerwire.Reference{}); err == nil {
			t.Error(name, "accepted as broker status")
		}
		if _, err := decodePreparedReview(body, "", "", "app", "", time.Now()); err == nil {
			t.Error(name, "accepted as prepared review")
		}
		if _, err := ParsePairing(body); err == nil {
			t.Error(name, "accepted as pairing")
		}
	}
}

// The agent forwards Dill's preflight result as the deployment preview. Only a
// succeeded one is a preview; failed, unknown and unsupported are refused.
func TestGoldenPreflightPreviewFromAgent(t *testing.T) {
	paths, err := filepath.Glob("../dill/testdata/dill-0.22.0/preflight/preview-*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", err)
	}
	journal, prior := strings.Repeat("a", 32), strings.Repeat("c", 32)
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Stdout json.RawMessage `json:"stdout"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(path, err)
		}
		var result struct{ Operation, Stack, Outcome string }
		if err := json.Unmarshal(fixture.Stdout, &result); err != nil {
			t.Fatal(path, err)
		}
		// The goldens use a placeholder for the engine socket digest.
		body := bytes.ReplaceAll(fixture.Stdout, []byte("sha256:"+strings.Repeat("1", 64)), []byte(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("unix:///run/docker.sock")))))
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if mode := map[string]string{"down": "remove", "start": "start"}[result.Operation]; mode != "" {
				w.Header().Set("X-Dill-Deployment-Mode", mode)
				w.Header().Set("X-Dill-Prior-Request", prior)
			}
			if id := r.Header.Get(journalHeader); id != "" {
				w.Header().Set(journalHeader, id)
			}
			w.Write(body)
		})
		c.bearer, c.deployBearer, c.epochCtx = "monitor", "deploy", context.Background()
		var preview *DeploymentPreview
		switch result.Operation {
		case "down":
			preview, err = c.PreviewRemoval(context.Background(), testEpoch, result.Stack)
		case "start":
			preview, err = c.PreviewLifecycle(context.Background(), testEpoch, result.Stack, "start", journal)
		default:
			preview, err = c.PreviewDeployment(context.Background(), testEpoch, journal, journal+journal, result.Stack)
		}
		if succeeded := result.Outcome == "succeeded"; (err == nil) != succeeded || (preview != nil) != succeeded {
			t.Error(filepath.Base(path), result.Outcome, "preview:", err)
		}
	}
}
