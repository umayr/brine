package agentclient

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/brokerwire"
)

const goldenDir = "../dill/testdata/dill-0.23.0"

// Placeholder identity used by the agent goldens.
var goldenID = strings.Repeat("0", 31) + "1"

func goldenSet(t *testing.T, set string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(goldenDir, set, "*"))
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", set, err)
	}
	files := map[string][]byte{}
	for _, path := range paths {
		if files[filepath.Base(path)], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// goldenClient answers every request with body, echoing the request ID and any
// journal header the way the agent does.
func goldenClient(t *testing.T, status int, body []byte, headers map[string]string) *Client {
	t.Helper()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/logs") && status == http.StatusOK {
			w.Header().Set("Content-Type", "application/x-ndjson")
		}
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		out := string(body)
		if id := r.Header.Get("X-Request-Id"); id != "" {
			out = strings.ReplaceAll(out, `"requestId":"`+goldenID+`"`, `"requestId":"`+id+`"`)
		}
		io.WriteString(w, out)
	})
	c.bearer, c.deployBearer, c.epochCtx = "monitor", "deploy", context.Background()
	return c
}

func TestGoldenAgentCapabilities(t *testing.T) {
	for name, raw := range goldenSet(t, "agent-capabilities") {
		var doc struct {
			Monitor    []string `json:"monitor"`
			Deployment []string `json:"deployment_grants"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(name, err)
		}
		got, err := goldenClient(t, 200, raw, nil).Capabilities(context.Background(), testEpoch)
		if err != nil || len(got) != len(doc.Monitor)+len(doc.Deployment) {
			t.Error(name, got, err)
		}
	}
}

func TestGoldenAgentDeploy(t *testing.T) {
	ctx := context.Background()
	for name, raw := range goldenSet(t, "agent-deploy") {
		if name == "journal.json" {
			var want struct{ JournalID string }
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			got, err := goldenClient(t, 200, raw, map[string]string{journalHeader: want.JournalID}).DeploymentJournal(ctx, testEpoch)
			if err != nil || got != want.JournalID {
				t.Error(name, got, err)
			}
			continue
		}
		var want DeploymentStatus
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(name, err)
		}
		got, err := goldenClient(t, 200, raw, nil).DeploymentStatus(ctx, testEpoch, want.RequestID)
		// Every reported value, including unknown effects and reasons, is kept.
		if a, b := fmt.Sprintf("%+v", got), fmt.Sprintf("%+v", want); err != nil || a != b {
			t.Error(name, a, err)
		}
	}
}

func TestGoldenAgentRead(t *testing.T) {
	ctx := context.Background()
	container := strings.Repeat("a", 64)
	for name, raw := range goldenSet(t, "agent-read") {
		var err error
		switch {
		case strings.HasPrefix(name, "error-"):
			status, convErr := strconv.Atoi(name[len(name)-len("000.json") : len(name)-len(".json")])
			var want struct {
				Error struct {
					Code      string
					Retryable bool
				}
			}
			if convErr != nil || json.Unmarshal(raw, &want) != nil {
				t.Fatal(name, convErr)
			}
			_, err = goldenClient(t, status, raw, nil).Inventory(ctx, testEpoch, nil, 100)
			var remote *RemoteError
			if !errors.As(err, &remote) || remote.Code != want.Error.Code || remote.Retryable != want.Error.Retryable {
				t.Error(name, err)
			}
			continue
		case name == "inventory.json", name == "inventory-page.json":
			var page InventoryPage
			page, err = goldenClient(t, 200, raw, nil).Inventory(ctx, testEpoch, nil, 100)
			if len(page.Items) == 0 || (page.NextCursor != nil) != (name == "inventory-page.json") {
				t.Error(name, page)
			}
		case name == "inspect.json":
			var got InspectResult
			got, err = goldenClient(t, 200, raw, nil).Inspect(ctx, testEpoch, container)
			if got.Stack != "demo" || got.Service != "web" || len(got.Inspect.Attachments) != 1 {
				t.Error(name, got)
			}
		case name == "reveal.json":
			// Grant verification is covered elsewhere; this is the reply shape.
			var got RevealResult
			err = goldenClient(t, 200, raw, nil).call(ctx, "/v1/reveal", testEpoch, struct{}{}, &got)
			if got.ContainerID != container || len(got.Env) != 2 {
				t.Error(name, "not decoded")
			}
		case name == "logs.ndjson", name == "logs-error.ndjson":
			var events []string
			err = goldenClient(t, 200, raw, nil).Logs(ctx, testEpoch, container, LogOptions{Tail: 10}, func(_ context.Context, e LogEvent) error {
				events = append(events, e.Type)
				return nil
			})
			want := "chunk,chunk,end"
			if name == "logs-error.ndjson" {
				var remote *RemoteError
				if !errors.As(err, &remote) || remote.Code != "ENGINE_UNAVAILABLE" || !remote.Retryable {
					t.Error(name, err)
				}
				want, err = "chunk", nil
			}
			if strings.Join(events, ",") != want {
				t.Error(name, events)
			}
		case name == "container-memory.json":
			var got ContainerMemory
			got, err = parseContainerMemory(raw, goldenID, container)
			if got.MemoryUsageBytes != 1048576 {
				t.Error(name, got)
			}
		case name == "container-metrics.json":
			var got ContainerMetrics
			got, err = parseContainerMetrics(raw, goldenID, container)
			// An unreported counter stays unavailable, not zero.
			if got.NetworkRxBytes == nil || *got.NetworkRxBytes != "0" || got.NetworkTxBytes != nil {
				t.Error(name, got)
			}
		case name == "session.json":
			var reply struct{ Data Proof }
			if err = json.Unmarshal(raw, &reply); err != nil {
				break
			}
			p := reply.Data
			key, keyErr := binaryText(p.AgentPublicKey, 32)
			if keyErr != nil {
				t.Fatal(name, keyErr)
			}
			err = VerifyProof(Binding{ed25519.PublicKey(key), p.EngineID, p.Generation, p.EngineKind, p.EngineSocket, p.DaemonID}, p, p.Nonce)
		default:
			t.Error(name, "has no contract: decode it here or say why Brine does not")
		}
		if err != nil {
			t.Error(name, err)
		}
	}
}

func TestGoldenPreparedUpdate(t *testing.T) {
	for name, raw := range goldenSet(t, "prepared-update") {
		var want PreparedReview
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(name, err)
		}
		got, err := decodePreparedReview(raw, want.TargetDigest, want.JournalID, want.Stack, want.PriorRequestID, want.ExpiresAt.Add(-time.Minute))
		if err != nil || got.CandidateDigest != want.CandidateDigest || len(got.Actions) != len(want.Actions) {
			t.Error(name, err)
		}
	}
}

// The broker goldens served to the HTTPS broker client. The local transport's
// files are decoded in internal/dill.
func TestGoldenBrokerFromAgent(t *testing.T) {
	ctx := context.Background()
	files := goldenSet(t, "broker")
	var journal BrokerJournal
	var retirement brokerwire.Retirement
	if json.Unmarshal(files["journal.json"], &journal) != nil || json.Unmarshal(files["retirement-request.json"], &retirement) != nil {
		t.Fatal("unreadable goldens")
	}
	scope := retirement.Scope
	// The goldens' endpoint and preview target digests are placeholders.
	endpoint := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("unix:///run/docker.sock")))
	bind := func(name string) []byte {
		return []byte(strings.NewReplacer(
			scope.EndpointDigest, endpoint,
			"sha256:"+strings.Repeat("1", 64), endpoint,
			"sha256:"+strings.Repeat("2", 64), scope.TargetDigest,
			`"stack":"synthetic"`, `"stack":"demo"`,
			"2026-01-01T00:05:00Z", time.Now().Add(4*time.Minute).UTC().Format(time.RFC3339),
		).Replace(string(files[name])))
	}
	client := func(name string) *BrokerClient {
		c := goldenClient(t, 200, bind(name), map[string]string{journalHeader: journal.JournalID, "X-Dill-Deployment-Mode": "create"})
		return &BrokerClient{pair: &OperatorDeployClient{deploy: c}, targetDigest: journal.TargetDigest}
	}
	var review struct{ Reference brokerwire.Reference }
	if err := json.Unmarshal(bind("review.json"), &review); err != nil {
		t.Fatal(err)
	}
	ref := review.Reference
	stage, id := strings.Repeat("b", 32), strings.Repeat("2", 32)
	item, err := brokerwire.NewItem("password", []byte("synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	for name := range files {
		switch name {
		case "journal.json":
			_, err = client(name).Journal(ctx, testEpoch)
		case "requirements.json":
			var reply struct{ SourceDigest string }
			if err = json.Unmarshal(files[name], &reply); err != nil {
				break
			}
			_, err = client(name).Requirements(ctx, testEpoch, journal.JournalID, stage, strings.TrimPrefix(reply.SourceDigest, "sha256:"), "demo")
		case "prepare.json":
			_, err = client(name).Prepare(ctx, testEpoch, journal.JournalID, stage, brokerwire.Envelope{Scope: ref.Scope, Items: []brokerwire.Item{item}})
		case "retirement-prepared.json":
			var request brokerwire.Retirement
			if err = json.Unmarshal(bind("retirement-request.json"), &request); err != nil {
				break
			}
			_, err = client(name).Retire(ctx, testEpoch, journal.JournalID, stage, request)
		case "review.json":
			_, _, err = client(name).Review(ctx, testEpoch, journal.JournalID, stage, ref)
		case "apply-succeeded.json", "apply-failed.json":
			var got BrokerStatusResult
			got, err = client(name).Apply(ctx, testEpoch, journal.JournalID, stage, id, endpoint, "create", ref)
			if want := map[bool]string{true: "succeeded", false: "failed"}[name == "apply-succeeded.json"]; got.Status.State != want {
				t.Error(name, got.Status.State)
			}
		case "status-succeeded.json":
			_, err = client(name).Status(ctx, testEpoch, journal.JournalID, id, ref)
		case "inputs.json", "retirement-request.json", "local-journal.json", "local-journal-mismatch.json":
			continue
		default:
			t.Error(name, "has no contract: decode it here or say why Brine does not")
		}
		if err != nil {
			t.Error(name, err)
		}
	}
}
