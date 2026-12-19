package remoteui

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dillserve"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/targetregistry"
)

func TestPartialFailureAlertOnlyForPartialFailure(t *testing.T) {
	for _, tc := range []struct {
		state, effects string
		alert          bool
	}{
		{"failed", "partial", true}, {"succeeded", "complete", false},
		{"running", "unknown", false}, {"failed", "none", false}, {"unknown", "unknown", false},
	} {
		t.Run(tc.state+"-"+tc.effects, func(t *testing.T) {
			var body bytes.Buffer
			err := deploymentView.Execute(&body, deploymentPage{Status: &agentclient.DeploymentStatus{State: tc.state, Effects: tc.effects}})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(body.String(), "The operation failed after partially changing the target.") != tc.alert {
				t.Fatalf("unexpected partial alert: %s", body.String())
			}
		})
	}
}

func TestFailedStatusShowsEscapedReason(t *testing.T) {
	status := &agentclient.DeploymentStatus{State: "failed", Effects: "partial", OperationID: "op_" + strings.Repeat("a", 32), Errors: []agentclient.StatusError{
		{Code: "READINESS_TIMEOUT", Message: `Service <b>web</b> "not" ready & timed out.`},
	}}
	var body bytes.Buffer
	if err := deploymentView.Execute(&body, deploymentPage{Status: status}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<code>READINESS_TIMEOUT</code>: Service &lt;b&gt;web&lt;/b&gt; &#34;not&#34; ready &amp; timed out."} {
		if !strings.Contains(body.String(), want) {
			t.Fatalf("missing %q in %s", want, body.String())
		}
	}
	if strings.Contains(body.String(), "<b>") {
		t.Fatal("message not escaped")
	}
	body.Reset()
	if err := deploymentView.Execute(&body, deploymentPage{Status: &agentclient.DeploymentStatus{State: "failed", Effects: "none"}}); err != nil || strings.Contains(body.String(), "Reason reported") {
		t.Fatalf("reason shown without errors: %v", err)
	}
}

func TestRemoteDeploymentReviewStageCreateStatus(t *testing.T) {
	data := t.TempDir()
	fs, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	stack, err := fs.Create("synthetic", "original-reviewed-project")
	if err != nil {
		t.Fatal(err)
	}
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	pub := priv.Public().(ed25519.PublicKey)
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	deployToken := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	const socket = "unix:///run/docker.sock"
	const engine = "11111111-1111-4111-8111-111111111111"
	const epoch = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	stage := strings.Repeat("1", 32)
	gold, err := os.ReadFile("../dill/testdata/dill-0.27.0/preflight/preview-up-create.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct{ Stdout json.RawMessage }
	if json.Unmarshal(gold, &golden) != nil {
		t.Fatal("invalid fixture")
	}
	plan := bytes.ReplaceAll(golden.Stdout, []byte("sha256:"+strings.Repeat("1", 64)), []byte(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))))
	var previewResult struct {
		Selection string `json:"selectionDigest"`
	}
	if json.Unmarshal(plan, &previewResult) != nil || previewResult.Selection == "" {
		t.Fatal("fixture missing reviewed selection")
	}
	removeFixture, err := os.ReadFile("../dill/testdata/dill-0.27.0/preflight/preview-down-absent.json")
	if err != nil || json.Unmarshal(removeFixture, &golden) != nil {
		t.Fatal("invalid synthetic removal preview fixture")
	}
	removePlan := bytes.ReplaceAll(golden.Stdout, []byte("sha256:"+strings.Repeat("1", 64)), []byte(fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))))
	var removeSelection struct {
		Selection string `json:"selectionDigest"`
	}
	if json.Unmarshal(removePlan, &removeSelection) != nil || removeSelection.Selection == "" {
		t.Fatal("removal fixture missing selection digest")
	}
	prior := strings.Repeat("c", 32)
	var removePreviews, removeCalls, removeGETs atomic.Int32
	var removalRequest atomic.Value
	var removeRefusal atomic.Value // string: coded refusal for the next remove
	var calls atomic.Int32
	var checkedMode atomic.Bool
	var outsideOwner atomic.Bool
	var checkedCalls, checkedStatusCalls atomic.Int32
	var checkedPrior atomic.Value
	var manifest, catalogDigest atomic.Value
	var differentManifest atomic.Bool
	var catalogReads, previewCalls atomic.Int32
	var operationID atomic.Value
	var fenceCalls, fenceState, manualFenceState atomic.Int32
	var partial atomic.Bool
	var statusGETs, preparedStatusCase, preparedCaptures atomic.Int32
	var preparedEnabled atomic.Bool
	var preparedApplies atomic.Int32
	var preparedSubmitted atomic.Value
	preparedTarget := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("dill-local-docker-v1\x00daemon")))
	preparedRequestID := strings.Repeat("1", 32)
	journal, stranded, unknown := strings.Repeat("d", 32), strings.Repeat("e", 32), strings.Repeat("f", 32)
	unbound := strings.Repeat("9", 32)
	var unboundGETs atomic.Int32
	enabled := atomic.Bool{}
	enabled.Store(true)
	agent := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := token
		if r.URL.Path != "/v1/session" && r.URL.Path != "/v1/capabilities" {
			expected = deployToken
		}
		if r.Header.Get("Authorization") != "Bearer "+expected {
			t.Error("missing bearer credential")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/session":
			var q struct{ Nonce string }
			if json.NewDecoder(r.Body).Decode(&q) != nil {
				t.Error("invalid challenge")
				return
			}
			p := agentclient.Proof{AgentID: fmt.Sprintf("%x", sha256.Sum256(pub)), AgentPublicKey: base64.RawURLEncoding.EncodeToString(pub), EngineID: engine, Generation: 1, EngineKind: "docker", EngineSocket: socket, DaemonID: "daemon", Epoch: epoch, Nonce: q.Nonce}
			msg, _ := agentclient.SessionBytes(p)
			p.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, msg))
			raw, _ := json.Marshal(p)
			fmt.Fprintf(w, `{"version":"brine.agent.read/1","requestId":%q,"data":%s}`, r.Header.Get("X-Request-Id"), raw)
		case "/v1/capabilities":
			grants := `["preview","status"]`
			if preparedEnabled.Load() {
				grants = `["candidate-prepare","candidate-apply","status"]`
			}
			fmt.Fprintf(w, `{"schema":"dill.agent.capabilities.v1","monitor":["capabilities","session"],"deployment_grants":%s}`, grants)
		case "/v1/deploy/candidates":
			preparedCaptures.Add(1)
			var fields map[string]string
			if json.NewDecoder(r.Body).Decode(&fields) != nil || r.Method != http.MethodPost || r.Header.Get("X-Dill-Journal-Id") != journal || fields["stageId"] != stage || fields["stack"] != "synthetic" || fields["selectionDigest"] != "sha256:"+strings.Repeat("b", 64) || fields["priorRequestId"] != stranded {
				t.Error("prepared capture did not use saved preview bindings")
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			fmt.Fprintf(w, `{"schema":"dill.prepared-update/1","candidateDigest":%q,"targetDigest":%q,"journalId":%q,"stack":"synthetic","priorRequestId":%q,"expiresAt":%q,"actions":[{"service":"web","action":"recreate","image":%q}]}`,
				"sha256:"+strings.Repeat("c", 64), preparedTarget, journal, stranded, time.Now().UTC().Add(time.Minute).Format(time.RFC3339), "docker.io/library/alpine@sha256:"+strings.Repeat("f", 64))
		case "/v1/deploy/candidate-apply":
			preparedApplies.Add(1)
			var fields map[string]string
			if json.NewDecoder(r.Body).Decode(&fields) != nil || r.Method != http.MethodPost || r.Header.Get("X-Dill-Journal-Id") != journal || len(fields) != 3 || fields["confirm"] != "apply-reviewed-candidate" || fields["candidateDigest"] != "sha256:"+strings.Repeat("c", 64) {
				t.Error("prepared apply did not use exact review bindings")
			}
			saved, err := fs.GetManualIntent(fields["requestId"])
			if err != nil || saved.Resolved || saved.Mode != store.ManualPreparedUpdate || saved.CandidateDigest != fields["candidateDigest"] || saved.Journal != journal || saved.PriorRequest != stranded {
				t.Error("prepared request reached target before durable exact intent")
			}
			preparedSubmitted.Store(fields["requestId"])
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/v1/snapshots":
			type file struct {
				Path   string `json:"path"`
				Length int    `json:"length"`
				SHA256 string `json:"sha256"`
			}
			var req struct {
				Entrypoint string
				Files      []struct {
					file
					Bytes []byte
				}
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil {
				t.Error("invalid snapshot")
				return
			}
			files := make([]file, 0, len(req.Files))
			found := false
			for _, row := range req.Files {
				observed := file{Path: row.Path, Length: len(row.Bytes), SHA256: fmt.Sprintf("%x", sha256.Sum256(row.Bytes))}
				if row.file != observed {
					t.Error("uploaded metadata did not match the uploaded bytes")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if row.Path == req.Entrypoint {
					found = string(row.Bytes) == "original-reviewed-project"
					if differentManifest.Load() {
						// Use equally sized alternate fixture bytes: the catalog
						// differs in exactly one valid field, the file digest.
						alternate := bytes.Repeat([]byte{'x'}, observed.Length)
						observed.SHA256 = fmt.Sprintf("%x", sha256.Sum256(alternate))
					}
				}
				files = append(files, observed)
			}
			if !found {
				t.Error("uploaded bytes were not the reviewed capture")
			}
			raw, _ := json.Marshal(struct {
				Schema     string `json:"schema"`
				Entrypoint string `json:"entrypoint"`
				Files      []file `json:"files"`
			}{"dill.snapshot.manifest.v1", req.Entrypoint, files})
			digest := fmt.Sprintf("%x", sha256.Sum256(raw))
			catalog := fmt.Sprintf(`{"stage_id":%q,"manifest":%s,"manifest_sha256":%q}`, stage, raw, digest)
			if differentManifest.Load() {
				if _, err := dillserve.ParseCatalog(r.Context(), stage, []byte(catalog)); err != nil {
					t.Errorf("mismatched fixture must still be a valid catalog: %v", err)
				}
			}
			manifest.Store(catalog)
			catalogDigest.Store(digest)
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"status":"staged","stage_id":%q}`, stage)
		case "/v1/snapshots/" + stage:
			catalogReads.Add(1)
			fmt.Fprint(w, manifest.Load().(string))
		case "/v1/deploy/journal":
			w.Header().Set("X-Dill-Journal-Id", journal)
			fmt.Fprintf(w, `{"journalId":%q}`, journal)
		case "/v1/deploy/stop-preview":
			if !checkedMode.Load() {
				t.Error("unexpected owner probe")
				w.WriteHeader(409)
				return
			}
			var owner map[string]any
			fixture, err := os.ReadFile("../dill/testdata/dill-0.27.0/preflight/preview-up-config-noop.json")
			var envelope struct{ Stdout map[string]any }
			if err != nil || json.Unmarshal(fixture, &envelope) != nil {
				t.Error("owner fixture")
				return
			}
			owner = envelope.Stdout
			owner["operation"], owner["stack"] = "stop", "synthetic"
			owner["target"].(map[string]any)["endpointDigest"] = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(socket)))
			for _, v := range owner["resources"].([]any) {
				row := v.(map[string]any)
				row["action"] = "retain"
				if row["kind"] == "container" {
					row["action"] = "stop"
				}
			}
			prior := checkedPrior.Load().(string)
			if outsideOwner.Load() {
				prior = strings.Repeat("9", 32)
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			w.Header().Set("X-Dill-Deployment-Mode", "stop")
			w.Header().Set("X-Dill-Prior-Request", prior)
			json.NewEncoder(w).Encode(owner)
		case "/v1/deploy/preview":
			previewCalls.Add(1)
			var f map[string]string
			if json.NewDecoder(r.Body).Decode(&f) != nil || f["stageId"] != stage || f["stack"] != "synthetic" || f["manifestSha256"] != catalogDigest.Load() {
				t.Error("preview not bound to staged catalog")
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			if checkedMode.Load() {
				w.Header().Set("X-Dill-Deployment-Mode", "update")
				w.Header().Set("X-Dill-Prior-Request", checkedPrior.Load().(string))
			}
			if enabled.Load() {
				w.Header().Set("X-Dill-Create-Enabled", "1")
			}
			_, _ = w.Write(plan)
		case "/v1/deploy/checked-apply":
			checkedCalls.Add(1)
			var f map[string]string
			if !checkedMode.Load() || r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&f) != nil || len(f) != 7 || f["confirm"] != "update" || f["priorRequestId"] != checkedPrior.Load().(string) || f["stack"] != "synthetic" || f["stageId"] != stage || f["manifestSha256"] != catalogDigest.Load() || f["selectionDigest"] != previewResult.Selection || f["requestId"] != strings.Repeat("7", 32) || r.Header.Get("X-Dill-Journal-Id") != journal {
				t.Error("checked update lost exact owner binding")
			}
			persisted, err := store.NewFSStore(data)
			if err != nil {
				t.Error(err)
				return
			}
			s, err := persisted.Get("synthetic")
			if err != nil || s.RemoteGit.Request != f["requestId"] || s.RemoteGit.Phase != "pending" || s.RemoteGit.Journal != journal {
				t.Error("checked apply preceded durable pending intent")
			}
			// An HTTP error response is not a target receipt.
			w.WriteHeader(http.StatusBadGateway)
		case "/v1/deploy/apply", "/v1/deploy/journal-apply":
			w.Header().Set("X-Dill-Journal-Id", journal)
			calls.Add(1)
			var f map[string]string
			if json.NewDecoder(r.Body).Decode(&f) != nil || f["stageId"] != stage || f["confirm"] != "create" || f["stack"] != "synthetic" {
				t.Error("invalid create request")
			}
			if !partial.Load() && (f["manifestSha256"] != catalogDigest.Load() || f["selectionDigest"] != previewResult.Selection) {
				t.Error("apply not bound to staged catalog and reviewed selection")
			}
			if calls.Load() == 2 {
				persisted, err := store.NewFSStore(data)
				if err != nil {
					t.Error(err)
					return
				}
				s, err := persisted.Get("synthetic")
				if err != nil || s.RemoteGit == nil || s.RemoteGit.Request != f["requestId"] || s.RemoteGit.Phase != "pending" || s.RemoteGit.Journal != journal || r.URL.Path != "/v1/deploy/journal-apply" || r.Header.Get("X-Dill-Journal-Id") != journal {
					t.Error("Git apply sent before durable intent")
					return
				}
			}
			if calls.Load() == 1 {
				reopened, err := store.NewFSStore(data)
				if err != nil {
					t.Fatal(err)
				}
				intent, err := reopened.GetManualIntent(f["requestId"])
				if err != nil || intent.Stack != f["stack"] || intent.Journal != journal || intent.Resolved {
					t.Error("manual apply preceded durable bound intent")
					w.WriteHeader(409)
					return
				}
			}
			operationID.Store(f["requestId"])
			if partial.Load() {
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"failed","effects":"partial","operationId":%q}`, f["requestId"], "op_"+f["requestId"])
				return
			}
			// Simulate an ambiguous response; the durable status is discoverable separately.
			w.WriteHeader(502)
		case "/v1/deploy/remove-preview":
			removePreviews.Add(1)
			var f map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&f) != nil || len(f) != 1 || f["stack"] != "synthetic" {
				t.Error("unexpected remove preview request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			w.Header().Set("X-Dill-Deployment-Mode", "remove")
			w.Header().Set("X-Dill-Prior-Request", prior)
			_, _ = w.Write(removePlan)
		case "/v1/deploy/remove":
			removeCalls.Add(1)
			var f map[string]string
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&f) != nil || len(f) != 5 ||
				f["stack"] != "synthetic" || f["selectionDigest"] != removeSelection.Selection ||
				f["priorRequestId"] != prior || f["confirm"] != "remove" || f["requestId"] == "" {
				t.Error("remove did not preserve the preview binding")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			removalRequest.Store(f["requestId"])
			if code, _ := removeRefusal.Load().(string); code != "" {
				w.Header().Set("X-Dill-Journal-Id", journal)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				fmt.Fprintf(w, `{"refused":{"code":%q,"message":"fixed text","effects":"none"}}`, code)
				return
			}
			// An ambiguous 502: only this synthetic provider records seeing the request.
			w.WriteHeader(http.StatusBadGateway)
		case "/v1/deploy/fence":
			fenceCalls.Add(1)
			var f map[string]string
			if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if f["requestId"] != stranded && f["stack"] == "synthetic" && f["confirm"] == "fence-if-unadmitted" && r.Header.Get("X-Dill-Journal-Id") == journal {
				w.Header().Set("X-Dill-Journal-Id", journal)
				if manualFenceState.Load() == 1 {
					fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"unknown","effects":"unknown"}`, f["requestId"])
					return
				}
				if manualFenceState.Load() == 2 {
					w.Header().Set("X-Dill-Journal-Id", strings.Repeat("9", 32))
				}
				if manualFenceState.Load() == 3 {
					w.Header().Del("X-Dill-Journal-Id")
				}
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"failed","effects":"partial","operationId":%q}`, f["requestId"], "op_"+f["requestId"])
				return
			}
			if f["requestId"] != stranded || f["stack"] != "synthetic" || f["confirm"] != "fence-if-unadmitted" || r.Header.Get("X-Dill-Journal-Id") != journal {
				t.Error("unbound fence request")
				w.WriteHeader(409)
				return
			}
			w.Header().Set("X-Dill-Journal-Id", journal)
			if fenceState.Load() == 1 {
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"unknown","effects":"unknown"}`, stranded)
				return
			}
			if fenceState.Load() == 2 {
				w.Header().Set("X-Dill-Journal-Id", strings.Repeat("c", 32))
			}
			if fenceState.Load() == 3 {
				w.Header().Set("X-Dill-Journal-Capacity", "low")
				w.WriteHeader(http.StatusInsufficientStorage)
				return
			}
			fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"not-admitted","effects":"none"}`, stranded)
		case "/v1/deploy/operations/" + strings.Repeat("7", 32), "/v1/deploy/operations/" + strings.Repeat("8", 32):
			checkedStatusCalls.Add(1)
			if r.Method != http.MethodGet || r.Header.Get("X-Dill-Journal-Id") != journal {
				t.Error("checked recovery status lost exact journal")
			}
			w.WriteHeader(http.StatusNotFound)
		case "/v1/deploy/operations/" + stranded:
			http.NotFound(w, r)
		case "/v1/deploy/operations/" + unknown:
			fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"unknown","effects":"unknown"}`, unknown)
		case "/v1/deploy/operations/" + unbound:
			if r.Method != http.MethodGet || r.Header.Get("X-Dill-Journal-Id") != "" || r.ContentLength != 0 {
				t.Error("generic status must be a bodyless, unbound GET")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			unboundGETs.Add(1)
			// Even a reply header cannot bind a request to its original journal.
			w.Header().Set("X-Dill-Journal-Id", journal)
			fmt.Fprintf(w, `{"requestId":%q,"stack":"unverified-stack","state":"not-admitted","effects":"none"}`, unbound)
		default:
			if id, _ := removalRequest.Load().(string); id != "" && r.URL.Path == "/v1/deploy/operations/"+id {
				if r.Method != http.MethodGet || r.ContentLength != 0 || r.Header.Get("X-Dill-Journal-Id") != journal {
					t.Error("expected a bodyless journal-bound status GET after lost response")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("X-Dill-Journal-Id", journal)
				removeGETs.Add(1)
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"unknown","effects":"unknown"}`, id)
				return
			}
			if r.Header.Get("X-Dill-Journal-Id") != "" {
				w.Header().Set("X-Dill-Journal-Id", journal)
			}
			if id, _ := preparedSubmitted.Load().(string); id != "" && r.URL.Path == "/v1/deploy/operations/"+id {
				if r.Method != http.MethodGet || r.Header.Get("X-Dill-Journal-Id") != journal {
					t.Error("prepared recovery did not use exact journal GET")
				}
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"succeeded","effects":"complete","operationId":%q}`, id, "op_"+id)
				return
			}
			if r.URL.Path == "/v1/deploy/operations/"+preparedRequestID {
				statusGETs.Add(1)
				if r.Method != http.MethodGet || r.Header.Get("X-Dill-Journal-Id") != journal {
					t.Error("prepared lookup did not use exact journal GET")
				}
				state, effects, op := "succeeded", "complete", "op_"+preparedRequestID
				switch preparedStatusCase.Load() {
				case 1:
					w.WriteHeader(http.StatusNotFound)
					return
				case 2:
					state, effects, op = "unknown", "unknown", ""
				case 3:
					state, effects = "failed", "partial"
				case 4:
					w.Header().Set("X-Dill-Journal-Id", strings.Repeat("8", 32))
				}
				fmt.Fprintf(w, `{"requestId":%q,"stack":"prepared-fixture","state":%q,"effects":%q,"operationId":%q}`, preparedRequestID, state, effects, op)
				return
			}
			id, _ := operationID.Load().(string)
			if id == "" || r.URL.Path != "/v1/deploy/operations/"+id {
				t.Error("unexpected route")
				http.NotFound(w, r)
				return
			}
			if r.Method != http.MethodGet {
				t.Errorf("status lookup used %s", r.Method)
			}
			statusGETs.Add(1)
			if partial.Load() {
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"failed","effects":"partial","operationId":%q}`, id, "op_"+id)
			} else {
				fmt.Fprintf(w, `{"requestId":%q,"stack":"synthetic","state":"succeeded","effects":"complete","operationId":%q}`, id, "op_"+id)
			}
		}
	}))
	defer agent.Close()
	pin := sha256.Sum256(agent.Certificate().Raw)
	bundle := fmt.Sprintf(`{"version":1,"certificateSha256":%q,"token":%q,"agentPublicKey":%q,"engineId":%q,"generation":1,"engineKind":"docker","engineSocket":%q,"daemonId":"daemon"}`, hex.EncodeToString(pin[:]), token, hex.EncodeToString(pub), engine, socket)
	reg, err := targetregistry.Open(filepath.Join(t.TempDir(), "targets"))
	if err != nil {
		t.Fatal(err)
	}
	row := targetregistry.Record{ID: "demo", Revision: 1, HTTPSAddress: strings.TrimPrefix(agent.URL, "https://"), HTTPSPairing: targetregistry.PairingSecret(bundle)}
	if err := reg.AddContext(context.Background(), row, row); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(auth.Config{User: "admin", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewDeployment(a, reg, fs)
	if err == nil {
		h.SetDeploymentCredentials(testDeploymentCredentials(deployToken))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	normalObserved := &executionFixture{}
	observedActions := map[string]int{}
	h.SetExecutionObserver(func(_ context.Context, m ExecutionMetadata) (ExecutionObservation, error) {
		observedActions[m.Action]++
		return normalObserved, nil
	})
	t.Cleanup(func() {
		if observedActions["plan"] == 0 || observedActions["deploy"] == 0 || observedActions["remove"] == 0 || normalObserved.starts != normalObserved.finishes {
			t.Fatal("normal reviewed UI paths bypassed execution observation", observedActions, normalObserved)
		}
	})
	login := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader("user=admin&password=secret"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	a.HandleLogin(login, r)
	cookie := login.Result().Cookies()[0]
	handler := h.Protected()
	invoke := func(method, path string, params url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(params.Encode()))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), token) {
			t.Fatal("credential in response")
		}
		return w
	}
	field := func(w *httptest.ResponseRecorder, name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if len(m) != 2 {
			t.Fatalf("missing %s, HTTP %d: %s", name, w.Code, w.Body.String())
		}
		return m[1]
	}
	csrf := field(invoke("GET", deployPath+"?host=demo", nil), "_csrf")
	session := fmt.Sprintf("%x", sha256.Sum256([]byte("brine-remote-deployment\x00"+csrf)))
	t.Run("history-removal-refuses-rotated-credential", func(t *testing.T) {
		oldHistory, oldCredentials := h.history, h.credentials
		defer func() { h.history, h.credentials = oldHistory, oldCredentials }()
		h.history = &attendedHistory{}
		id := h.add(deploymentReview{CredentialRevision: testCredentialRevision(h, row), Session: session, Host: "demo", Stack: "synthetic", Mode: "remove", TargetDigest: targetDigest(row), Expiry: time.Now().Add(time.Minute)})
		h.credentials = testDeploymentCredentials(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
		before := removeCalls.Load()
		w := invoke("POST", deployPath+"/create", url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {"remove"}})
		if w.Code != 409 || removeCalls.Load() != before {
			t.Fatal("history removal dispatched under unreviewed credential", w.Code)
		}
	})
	for _, mode := range []string{"create", "update", "remove"} {
		for _, tc := range []struct {
			name  string
			err   error
			stack *store.Stack
		}{
			{"unreadable", fmt.Errorf("metadata unreadable"), nil},
			{"malformed", fmt.Errorf("metadata malformed"), nil},
			{"nil", nil, nil},
			{"wrong-name", nil, &store.Stack{Name: "other"}},
			{"missing", fmt.Errorf("lookup: %w", store.ErrStackNotFound), nil},
		} {
			if mode == "remove" && tc.name == "missing" {
				continue
			} // existing remote-only removal remains supported
			t.Run("overlap-"+mode+"-"+tc.name, func(t *testing.T) {
				original := h.stacks
				h.stacks = overlapErrorStore{StackStore: original, err: tc.err, stack: tc.stack}
				defer func() { h.stacks = original }()
				beforeApply, beforeRemove := calls.Load(), removeCalls.Load()
				id := h.add(deploymentReview{CredentialRevision: testCredentialRevision(h, row), Session: session, Host: "demo", Stack: "synthetic", Mode: mode, TargetDigest: targetDigest(row), Expiry: time.Now().Add(time.Minute)})
				w := invoke("POST", deployPath+"/create", url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {mode}})
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Cannot verify remote Git overlap") {
					t.Fatalf("expected fail-closed overlap rejection: %d %s", w.Code, w.Body.String())
				}
				if calls.Load() != beforeApply || removeCalls.Load() != beforeRemove {
					t.Fatal("unreadable overlap state reached mutation")
				}
			})
		}
	}
	t.Run("missing-metadata-blocks-removal", func(t *testing.T) {
		path := filepath.Join(data, "stacks", "synthetic", "meta.json")
		metadata, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.WriteFile(path, metadata, 0600); err != nil {
				t.Fatal(err)
			}
		}()
		id := h.add(deploymentReview{CredentialRevision: testCredentialRevision(h, row), Session: session, Host: "demo", Stack: "synthetic", Mode: "remove", TargetDigest: targetDigest(row), Expiry: time.Now().Add(time.Minute)})
		before := removeCalls.Load()
		w := invoke("POST", deployPath+"/create", url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {"remove"}})
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Cannot verify remote Git overlap") || removeCalls.Load() != before {
			t.Fatalf("missing metadata removal: %d %s", w.Code, w.Body.String())
		}
	})
	for _, tc := range []struct {
		name, target, message string
		expiry                time.Time
	}{
		{"expired", targetDigest(row), "Missing, expired, or already used confirmation", time.Now().Add(-time.Minute)},
		{"changed target", "different-reviewed-target", "Target was re-paired; no creation sent", time.Now().Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := h.add(deploymentReview{CredentialRevision: testCredentialRevision(h, row), Session: session, Host: "demo", Stack: "synthetic", Mode: "create", TargetDigest: tc.target, Expiry: tc.expiry})
			if id == "" {
				t.Fatal("could not create confirmation fixture")
			}
			w := invoke("POST", deployPath+"/create", url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {"create"}})
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), tc.message) {
				t.Fatalf("expected reviewed confirmation to be rejected: HTTP %d", w.Code)
			}
			if calls.Load() != 0 {
				t.Fatal("rejected confirmation reached apply")
			}
		})
	}
	// Exercise the immediate result and a later GET against the same validated status.
	partial.Store(true)
	partialID := h.add(deploymentReview{CredentialRevision: testCredentialRevision(h, row), Session: session, Host: "demo", Stack: "synthetic", Journal: journal, StageID: stage, Manifest: strings.Repeat("a", 64), Selection: "sha256:" + strings.Repeat("b", 64), Mode: "create", TargetDigest: targetDigest(row), Expiry: time.Now().Add(time.Minute)})
	partialPath := deployPath + "?host=demo&id=" + partialID
	for _, w := range []*httptest.ResponseRecorder{
		invoke("POST", deployPath+"/create", url.Values{"_csrf": {csrf}, "id": {partialID}, "confirm": {"create"}}),
		invoke("GET", partialPath, nil),
	} {
		for _, want := range []string{`role="alert">The operation failed after partially changing the target.`, "Inspect the target and the recorded Dill operation", "do not retry", `value="` + partialID + `"`, `op_` + partialID, "Target: <bdi>demo</bdi>", `href="` + deployPath + `?host=demo&amp;id=` + partialID + `">Refresh status`, "Stack synthetic · State failed · Effects partial"} {
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
				t.Errorf("partial status missing %q (HTTP %d)", want, w.Code)
			}
		}
	}
	if calls.Load() != 1 || statusGETs.Load() != 1 || fenceCalls.Load() != 0 {
		t.Fatal("partial status lookup resubmitted or did not use GET")
	}
	resolveManual := func(id string) {
		t.Helper()
		before := calls.Load()
		w := invoke("POST", deployPath+"/recover", url.Values{"_csrf": {csrf}, "host": {"demo"}, "id": {id}, "confirm": {"check-and-fence"}})
		saved, err := fs.GetManualIntent(id)
		if w.Code != 200 || err != nil || !saved.Resolved || calls.Load() != before {
			t.Fatalf("manual recovery did not resolve without replay: HTTP %d err %v", w.Code, err)
		}
		fenceCalls.Store(0)
	}
	for _, tc := range []struct {
		name, csrfValue, host, confirm string
		mode                           int32
	}{
		{"csrf", "wrong", "demo", "check-and-fence", 0},
		{"host", csrf, "missing", "check-and-fence", 0},
		{"confirmation", csrf, "demo", "", 0},
		{"unknown", csrf, "demo", "check-and-fence", 1},
		{"wrong-journal", csrf, "demo", "check-and-fence", 2},
		{"missing-journal", csrf, "demo", "check-and-fence", 3},
	} {
		t.Run("manual-recovery-denial-"+tc.name, func(t *testing.T) {
			manualFenceState.Store(tc.mode)
			beforeFence := fenceCalls.Load()
			invoke("POST", deployPath+"/recover", url.Values{"_csrf": {tc.csrfValue}, "host": {tc.host}, "id": {partialID}, "confirm": {tc.confirm}})
			saved, err := fs.GetManualIntent(partialID)
			if err != nil || saved.Resolved || calls.Load() != 1 {
				t.Fatal("uncertain/unauthorized recovery released or replayed intent")
			}
			if tc.mode == 0 && fenceCalls.Load() != beforeFence {
				t.Fatal("denied request reached target")
			}
		})
	}
	manualFenceState.Store(0)
	t.Run("saved-intent-rejects-replaced-target", func(t *testing.T) {
		replacement, err := targetregistry.Open(filepath.Join(t.TempDir(), "replacement"))
		if err != nil {
			t.Fatal(err)
		}
		other := row
		other.HTTPSAddress = "127.0.0.1:1"
		if err = replacement.AddContext(context.Background(), other, other); err != nil {
			t.Fatal(err)
		}
		original := h.registry
		h.registry = replacement
		defer func() { h.registry = original }()
		beforeGET, beforeFence := statusGETs.Load(), fenceCalls.Load()
		invoke("GET", partialPath, nil)
		invoke("POST", deployPath+"/recover", url.Values{"_csrf": {csrf}, "host": {"demo"}, "id": {partialID}, "confirm": {"check-and-fence"}})
		saved, err := fs.GetManualIntent(partialID)
		if err != nil || saved.Resolved || statusGETs.Load() != beforeGET || fenceCalls.Load() != beforeFence {
			t.Fatal("replacement target reached or original intent cleared")
		}
	})
	resolveManual(partialID)
	t.Run("prepared-intent-verifies-exact-status-without-fence", func(t *testing.T) {
		id := preparedRequestID
		intent := store.ManualDeploymentIntent{Host: "demo", Target: targetDigest(row), Stack: "prepared-fixture", Mode: store.ManualPreparedUpdate,
			Request: id, PriorRequest: partialID, Journal: journal, Stage: stage, Manifest: strings.Repeat("a", 64),
			Selection: "sha256:" + strings.Repeat("b", 64), CandidateDigest: "sha256:" + strings.Repeat("c", 64)}
		if err := fs.SaveManualIntent(intent); err != nil {
			t.Fatal(err)
		}
		beforeGET, beforeFence, beforeApply := statusGETs.Load(), fenceCalls.Load(), calls.Load()
		w := invoke("POST", deployPath+"/recover", url.Values{"_csrf": {csrf}, "host": {"demo"}, "id": {id}, "confirm": {"check-and-fence"}})
		saved, err := fs.GetManualIntent(id)
		if w.Code != http.StatusConflict || err != nil || saved != intent || statusGETs.Load() != beforeGET || fenceCalls.Load() != beforeFence || calls.Load() != beforeApply {
			t.Fatal("prepared request was not refused on ordinary recovery", w.Code, err)
		}
		form := url.Values{"_csrf": {"wrong"}, "host": {"demo"}, "id": {id}, "confirm": {"verify-prepared-status"}}
		invoke("POST", deployPath+"/recover", form)
		if statusGETs.Load() != beforeGET {
			t.Fatal("bad CSRF reached target")
		}
		form.Set("_csrf", csrf)
		w = invoke("GET", deployPath+"?host=demo&id="+id, nil)
		saved, err = fs.GetManualIntent(id)
		if err != nil || saved.Resolved || !strings.Contains(w.Body.String(), "Verify original request") || strings.Contains(w.Body.String(), "Check and fence request") {
			t.Fatal("refresh changed local state or offered a target fence")
		}
		for _, c := range []int32{1, 2, 3, 4, 0} {
			preparedStatusCase.Store(c)
			w = invoke("POST", deployPath+"/recover", form)
			saved, err = fs.GetManualIntent(id)
			if w.Code != 200 || err != nil || saved.Resolved != (c == 0) {
				t.Fatalf("incorrect recovery resolution for fixture case %d: HTTP %d, %v", c, w.Code, err)
			}
			if (c == 1 || c == 4) && !strings.Contains(w.Body.String(), "Status unavailable") {
				t.Fatal("unavailable outcome was presented as known")
			}
		}
		if statusGETs.Load() != beforeGET+6 || fenceCalls.Load() != beforeFence || calls.Load() != beforeApply {
			t.Fatal("prepared verification sent an unexpected request")
		}
	})
	t.Run("prepared-review-and-one-shot-apply", func(t *testing.T) {
		makeReview := func() string {
			return h.add(deploymentReview{Session: session, Host: "demo", Stack: "synthetic", StageID: stage, Manifest: strings.Repeat("a", 64), Selection: "sha256:" + strings.Repeat("b", 64),
				Mode: "update", PriorRequestID: stranded, TargetDigest: targetDigest(row), CredentialRevision: testCredentialRevision(h, row), Journal: journal, Expiry: time.Now().Add(time.Minute), PreparedTarget: preparedTarget})
		}
		id := makeReview()
		before := calls.Load()
		guarded := func(path string, params url.Values) {
			t.Helper()
			checked := false
			h.SetLegacyGuard(func(_ context.Context, stack string, _ func()) error {
				checked = true
				if stack != "synthetic" {
					t.Errorf("protected-state classification used %q, not saved stack", stack)
				}
				return errors.New("fixture refuses protected or unreadable state")
			})
			defer h.SetLegacyGuard(nil)
			w := invoke("POST", deployPath+path, params)
			if !checked || w.Code != http.StatusConflict {
				t.Fatal("missing or bypassed prepared broker guard", path, w.Code)
			}
		}
		form := url.Values{"_csrf": {"wrong"}, "id": {id}, "confirm": {"prepare-update"}, "stack": {"ignored"}, "host": {"ignored"}}
		invoke("POST", deployPath+"/prepare", form)
		form.Set("_csrf", csrf)
		w := invoke("POST", deployPath+"/prepare", form)
		if !strings.Contains(w.Body.String(), "does not support prepared updates") || preparedCaptures.Load() != 0 {
			t.Fatal("unsupported target was not stopped before capture", w.Code)
		}
		preparedEnabled.Store(true)
		form.Set("id", makeReview())
		guarded("/prepare", form)
		if preparedCaptures.Load() != 0 {
			t.Fatal("prepared capture bypassed the protection decision")
		}
		w = invoke("POST", deployPath+"/prepare", form)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "Prepared update for") || !strings.Contains(w.Body.String(), "docker.io/library/alpine@sha256:") || strings.Contains(w.Body.String(), "Confirm update for this stack") || calls.Load() != before || preparedCaptures.Load() != 1 {
			t.Fatal("prepared review missing or ordinary apply was offered", w.Code)
		}
		candidateID := field(w, "id")
		w = invoke("POST", deployPath+"/prepare", form)
		if w.Code != http.StatusConflict || preparedCaptures.Load() != 1 || candidateID == "" {
			t.Fatal("preview was reused or candidate review ID missing", w.Code)
		}
		apply := url.Values{"_csrf": {csrf}, "id": {candidateID}, "confirm": {"update"}}
		w = invoke("POST", deployPath+"/apply-prepared", apply)
		if w.Code != http.StatusConflict || preparedApplies.Load() != 0 {
			t.Fatal("ordinary confirmation sent a prepared update", w.Code)
		}
		apply.Set("confirm", "apply-reviewed-candidate")
		apply.Set("_csrf", "wrong")
		invoke("POST", deployPath+"/apply-prepared", apply)
		if preparedApplies.Load() != 0 {
			t.Fatal("wrong CSRF sent a prepared update")
		}
		apply.Set("_csrf", csrf)
		apply.Set("stack", "ignored")
		guarded("/apply-prepared", apply)
		if preparedApplies.Load() != 0 || !h.manualClear("synthetic") {
			t.Fatal("protected apply reached target or wrote recovery intent")
		}
		w = invoke("POST", deployPath+"/apply-prepared", apply)
		if w.Code != 200 || preparedApplies.Load() != 1 || calls.Load() != before || !strings.Contains(w.Body.String(), "outcome unconfirmed") || h.manualClear("synthetic") {
			t.Fatal("ambiguous prepared apply lost its request or retried", w.Code)
		}
		w = invoke("POST", deployPath+"/apply-prepared", apply)
		if w.Code != http.StatusConflict || preparedApplies.Load() != 1 {
			t.Fatal("prepared review was reused", w.Code)
		}
		w = invoke("POST", deployPath+"/recover", url.Values{"_csrf": {csrf}, "host": {"demo"}, "id": {candidateID}, "confirm": {"verify-prepared-status"}})
		if w.Code != 200 || !h.manualClear("synthetic") || preparedApplies.Load() != 1 || calls.Load() != before || !strings.Contains(w.Body.String(), "State succeeded") {
			t.Fatal("exact prepared request could not be verified without replay", w.Code)
		}
	})
	partial.Store(false)
	calls.Store(0)
	params := url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}}
	t.Run("manual transfer review pins custody before upload", func(t *testing.T) {
		params := url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}}
		w := invoke("POST", deployPath+"/review", params)
		id := field(w, "id")
		if id == "" {
			t.Fatal("missing file review")
		}
		before := catalogReads.Load()
		old := h.credentials
		h.SetDeploymentCredentials(testDeploymentCredentials(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))))
		defer h.SetDeploymentCredentials(old)
		params.Set("id", id)
		params.Set("confirm", "transfer")
		w = invoke("POST", deployPath+"/stage", params)
		if w.Code != 409 || catalogReads.Load() != before {
			t.Fatal("stale custody review transferred", w.Code)
		}
	})
	t.Run("catalog must match reviewed bytes before preview", func(t *testing.T) {
		differentManifest.Store(true)
		defer differentManifest.Store(false)
		w := invoke("POST", deployPath+"/review", params)
		stageParams := url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}, "id": {field(w, "id")}, "confirm": {"transfer"}}
		w = invoke("POST", deployPath+"/stage", stageParams)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Staging or preview could not be confirmed") || strings.Contains(w.Body.String(), `action="/remote/deployment/create"`) {
			t.Fatalf("changed manifest did not suppress confirmation: HTTP %d", w.Code)
		}
		if catalogReads.Load() != 1 || previewCalls.Load() != 0 || calls.Load() != 0 {
			t.Fatal("expected one catalog read and no preview or apply")
		}
	})
	w := invoke("POST", deployPath+"/review", params)
	review := field(w, "id")
	if strings.Contains(w.Body.String(), "original-reviewed-project") {
		t.Fatal("source contents in HTML")
	}
	if err := os.WriteFile(stack.PklPath, []byte("changed-later"), 0600); err != nil {
		t.Fatal(err)
	}
	params.Set("id", review)
	params.Set("confirm", "transfer")
	w = invoke("POST", deployPath+"/stage", params)
	id := field(w, "id")
	if previewCalls.Load() != 1 || calls.Load() != 0 || !strings.Contains(w.Body.String(), "Create stack") {
		t.Fatal("stage unexpectedly applied")
	}
	params = url.Values{"id": {id}, "_csrf": {"wrong"}, "confirm": {"create"}}
	if w := invoke("POST", deployPath+"/create", params); w.Code == 200 || calls.Load() != 0 {
		t.Fatal("invalid CSRF admitted")
	}
	params.Set("_csrf", csrf)
	statusPath := deployPath + "?host=demo&id=" + id
	assertStatusControls := func(w *httptest.ResponseRecorder, requestID, host string) {
		t.Helper()
		body := w.Body.String()
		for _, want := range []string{
			`<label for="deployment-request-id">Request ID</label>`,
			`id="deployment-request-id" value="` + requestID + `" readonly`,
			`href="` + deployPath + `?host=` + host + `&amp;id=` + requestID + `">Refresh status</a>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("status view missing %q", want)
			}
		}
	}
	if w := invoke("POST", deployPath+"/create", params); !strings.Contains(w.Body.String(), "No retry was sent") || calls.Load() != 1 {
		t.Fatal("lost response not held", w.Code)
	} else {
		assertStatusControls(w, id, "demo")
	}
	if w := invoke("POST", deployPath+"/create", params); w.Code != 409 || calls.Load() != 1 {
		t.Fatal("create replayed", w.Code)
	}
	// Recreate both filesystem store and handler: no in-memory review survives.
	h.Close()
	reopenedStore, err := store.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	h, err = NewDeployment(a, reg, reopenedStore)
	if err == nil {
		h.SetExecutionObserver(func(_ context.Context, m ExecutionMetadata) (ExecutionObservation, error) {
			observedActions[m.Action]++
			return normalObserved, nil
		})
		h.SetDeploymentCredentials(testDeploymentCredentials(deployToken))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	handler = h.Protected()
	if w := invoke("GET", statusPath, nil); !strings.Contains(w.Body.String(), "State succeeded") || calls.Load() != 1 {
		t.Fatal("status did not reconcile request", w.Code)
	} else {
		assertStatusControls(w, id, "demo")
	}
	if w := invoke("GET", deployPath+"?host=demo&id="+unknown, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Outcome unknown. Dill recorded this request") || strings.Contains(w.Body.String(), "Status unavailable") {
		t.Fatal("recorded unknown was not distinguished from unavailable status", w.Code)
	} else {
		assertStatusControls(w, unknown, "demo")
	}
	w = invoke("GET", deployPath+"?host=demo&id="+unbound, nil)
	if body := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(body, `role="alert">Unverified status reply.`) ||
		!strings.Contains(body, "do not retry based on this result") || strings.Contains(body, "State not-admitted") ||
		strings.Contains(body, "Effects none") || strings.Contains(body, "unverified-stack") {
		t.Errorf("generic status was not rendered as unverified: HTTP %d", w.Code)
	}
	assertStatusControls(w, unbound, "demo")
	if unboundGETs.Load() != 1 || calls.Load() != 1 || fenceCalls.Load() != 0 {
		t.Fatal("unverified generic status did not use GET or sent a mutation")
	}
	for _, tc := range []struct {
		host, id string
		code     int
	}{{"demo", stranded, http.StatusOK}, {"missing", id, http.StatusConflict}} {
		w := invoke("GET", deployPath+"?host="+tc.host+"&id="+tc.id, nil)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), "Status unavailable") || !strings.Contains(w.Body.String(), "Check the original target and its journal, and inspect the target before taking further action; do not retry based on this result.") || calls.Load() != 1 || fenceCalls.Load() != 0 {
			t.Errorf("unavailable status for %s: HTTP %d", tc.host, w.Code)
		}
		assertStatusControls(w, tc.id, tc.host)
	}
	resolveManual(id)
	// Removal and its recovery must work even without a local registration.
	if err := fs.Delete("synthetic"); err != nil {
		t.Fatal(err)
	}
	t.Run("remove review binds prior request and permits only one submission", func(t *testing.T) {
		w := invoke(http.MethodPost, deployPath+"/remove-preview", url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}})
		id := field(w, "id")
		for _, want := range []string{`name="confirm" value="remove" required`, "Remove containers; keep data", "Save the status link before confirming"} {
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
				t.Fatalf("removal preview missing %q: HTTP %d", want, w.Code)
			}
		}
		if strings.Contains(w.Body.String(), "Create stack") || removePreviews.Load() != 1 || removeCalls.Load() != 0 {
			t.Fatal("preview sent a mutation or offered the wrong action")
		}
		confirm := url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {"create"}}
		if w := invoke(http.MethodPost, deployPath+"/create", confirm); w.Code != http.StatusConflict || removeCalls.Load() != 0 {
			t.Fatalf("wrong confirmation admitted: HTTP %d", w.Code)
		}
		confirm.Set("confirm", "remove")
		confirm.Set("priorRequestId", "not-the-reviewed-prior-request")
		w = invoke(http.MethodPost, deployPath+"/create", confirm)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "No retry was sent") || removeCalls.Load() != 1 || removalRequest.Load() != id {
			t.Fatalf("ambiguous removal result not tied to the original request: HTTP %d", w.Code)
		}
		assertStatusControls(w, id, "demo")
		if w := invoke(http.MethodPost, deployPath+"/create", confirm); w.Code != http.StatusConflict || removeCalls.Load() != 1 {
			t.Fatalf("repeat removal confirmation was not rejected: HTTP %d", w.Code)
		}
		w = invoke(http.MethodGet, deployPath+"?host=demo&id="+id, nil)
		assertStatusControls(w, id, "demo")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Outcome unknown") || removeGETs.Load() != 1 ||
			removeCalls.Load() != 1 || calls.Load() != 1 || fenceCalls.Load() != 0 || !strings.Contains(w.Body.String(), `check-and-fence`) {
			t.Fatalf("removal lookup was not read-only and uncertain: HTTP %d", w.Code)
		}
	})
	resolveManual(removalRequest.Load().(string))
	t.Run("coded refusal closes a removal as not admitted and unblocks a fresh review", func(t *testing.T) {
		removeRefusal.Store("NOT_ELIGIBLE")
		defer removeRefusal.Store("")
		w := invoke(http.MethodPost, deployPath+"/remove-preview", url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}})
		id := field(w, "id")
		before := removeCalls.Load()
		confirm := url.Values{"_csrf": {csrf}, "id": {id}, "confirm": {"remove"}}
		w = invoke(http.MethodPost, deployPath+"/create", confirm)
		body := w.Body.String()
		if w.Code != 200 || removeCalls.Load() != before+1 || !strings.Contains(body, "This stack is not eligible for that operation on the target. Nothing was started. Review again.") || !strings.Contains(body, `data-not-admitted="NOT_ELIGIBLE"`) {
			t.Fatalf("refusal not shown: HTTP %d %s", w.Code, body)
		}
		if strings.Contains(body, "No retry was sent") || strings.Contains(body, "Operation not confirmed") || strings.Contains(body, "State succeeded") {
			t.Fatal("refusal shown as unknown or success")
		}
		saved, err := fs.GetManualIntent(id)
		if err != nil || !saved.Resolved {
			t.Fatalf("refused removal left a pending intent: %+v %v", saved, err)
		}
		if w := invoke(http.MethodPost, deployPath+"/create", confirm); w.Code != http.StatusConflict || removeCalls.Load() != before+1 {
			t.Fatal("refused request ID was reused")
		}
		w = invoke(http.MethodPost, deployPath+"/remove-preview", url.Values{"_csrf": {csrf}, "host": {"demo"}, "stack": {"synthetic"}})
		if w.Code != 200 || field(w, "id") == id {
			t.Fatalf("fresh review blocked or reused ID: HTTP %d", w.Code)
		}
	})
	if _, err := fs.Create("synthetic", "original-reviewed-project"); err != nil {
		t.Fatal(err)
	}
	t.Run("git persists and reconciles the same request after restart", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git unavailable")
		}
		ctx := context.Background()
		if err := fs.Delete("synthetic"); err != nil {
			t.Fatal(err)
		}
		upstream := t.TempDir()
		run := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = upstream
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %s: %v: %s", args[0], err, out)
			}
			return strings.TrimSpace(string(out))
		}
		run("init", "-b", "deploy")
		run("config", "user.name", "Test")
		run("config", "user.email", "test@example.invalid")
		if err := os.WriteFile(filepath.Join(upstream, "compose.pkl"), []byte("original-reviewed-project"), 0600); err != nil {
			t.Fatal(err)
		}
		run("add", "compose.pkl")
		run("commit", "-m", "approved source")
		commit := run("rev-parse", "HEAD")
		work, err := fs.RepoDir("synthetic")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(work), 0700); err != nil {
			t.Fatal(err)
		}
		g := git.New()
		if err := g.Clone(ctx, upstream, "deploy", work); err != nil {
			t.Fatal(err)
		}
		if _, err := fs.CreateFromGit("synthetic", &store.GitSource{URL: upstream, Branch: "deploy"}, "compose.pkl"); err != nil {
			t.Fatal(err)
		}
		h.EnableGit(g)
		params := url.Values{"_csrf": {csrf}, "stack": {"synthetic"}, "host": {"demo"}}
		w := invoke("POST", deployPath+"/git", params)
		params.Set("source", field(w, "source"))
		params.Set("target", field(w, "target"))
		params.Set("mode", "enable")
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 409 {
			t.Fatal("Git enabled without trust confirmation", w.Code)
		}
		params.Set("confirm", "trusted")
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 200 {
			t.Fatal("Git enabling failed", w.Code)
		}
		if err := os.WriteFile(filepath.Join(work, "compose.pkl"), []byte("mutable checkout must not ship"), 0600); err != nil {
			t.Fatal(err)
		}
		// Keep exact deduplication after crossing the former 128-attempt limit.
		prior, err := fs.Get("synthetic")
		if err != nil {
			t.Fatal(err)
		}
		seed := *prior.RemoteGit
		var earlier []string
		for i := 1; i <= 128; i++ {
			earlier = append(earlier, fmt.Sprintf("%040x", i))
		}
		seed.Seen, seed.Commit = strings.Join(earlier, " "), earlier[len(earlier)-1]
		if err := fs.SwapRemoteGit("synthetic", seed.Source, prior.RemoteGit, &seed); err != nil {
			t.Fatal(err)
		}
		h.pollGit(ctx)
		got, err := fs.Get("synthetic")
		if err != nil || got.RemoteGit == nil || got.RemoteGit.Commit != commit || got.RemoteGit.Request == "" || calls.Load() != 2 {
			t.Fatal("lost response was not retained", err)
		}
		fs2, err := store.NewFSStore(data)
		if err != nil {
			t.Fatal(err)
		}
		restarted, err := NewDeployment(a, reg, fs2)
		if err == nil {
			restarted.SetDeploymentCredentials(testDeploymentCredentials(deployToken))
		}
		if err != nil {
			t.Fatal(err)
		}
		defer restarted.Close()
		restarted.EnableGit(g)
		restarted.pollGit(ctx)
		restarted.pollGit(ctx)
		got, err = fs2.Get("synthetic")
		if err != nil || got.RemoteGit.Phase != "succeeded" || got.RemoteGit.Request != "" || got.RemoteGit.Commit != commit || calls.Load() != 2 {
			t.Fatal("request not recovered or unexpectedly resubmitted", err)
		}
		// Model a crash after the local intent sync but before transmission.
		pending := *got.RemoteGit
		pending.Request, pending.Journal, pending.Phase, pending.Reason = stranded, journal, "pending", "awaiting-status"
		if err := fs2.SwapRemoteGit("synthetic", pending.Source, got.RemoteGit, &pending); err != nil {
			t.Fatal(err)
		}
		restarted.pollGit(ctx)
		readPolicy := func() *store.RemoteGitPolicy {
			t.Helper()
			s, err := fs2.Get("synthetic")
			if err != nil {
				t.Fatal(err)
			}
			return s.RemoteGit
		}
		if p := readPolicy(); p.Request != stranded || p.Reason != "status-unavailable" || fenceCalls.Load() != 0 {
			t.Fatal("404 cleared the pending request")
		}
		handler = restarted.Protected()
		params.Set("mode", "recover")
		params.Set("request", stranded)
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 409 || fenceCalls.Load() != 0 {
			t.Fatal("fence occurred without confirmation", w.Code)
		}
		params.Set("confirm", "fence-unadmitted")
		fenceState.Store(1)
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 200 || readPolicy().Request != stranded || !strings.Contains(w.Body.String(), "already admitted") {
			t.Fatal("unknown admission was cleared", w.Code)
		}
		fenceState.Store(2)
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 200 || readPolicy().Request != stranded || !strings.Contains(w.Body.String(), "No fence was verified") {
			t.Fatal("foreign journal proof was accepted", w.Code)
		}
		fenceState.Store(3)
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 200 || readPolicy().Request != stranded || !strings.Contains(w.Body.String(), "journal is full") {
			t.Fatal("full journal cleared pending intent or showed no warning", w.Code)
		}
		fenceState.Store(0)
		if w := invoke("POST", deployPath+"/git-config", params); w.Code != 200 || !strings.Contains(w.Body.String(), "without admitting it") {
			t.Fatal("fence was not verified", w.Code)
		}
		if p := readPolicy(); p.Enabled || p.Request != "" || p.Journal != "" || p.Reason != "not-admitted" || p.Seen != seed.Seen+" "+commit {
			t.Fatalf("incorrect recovery state: %+v", p)
		}
		restarted.pollGit(ctx)
		if calls.Load() != 2 || fenceCalls.Load() != 4 {
			t.Fatal("recovery caused an automatic submission")
		}
		for _, failRollback := range []bool{false, true} {
			t.Run(fmt.Sprintf("checked dispatch recovery rollback=%v", failRollback), func(t *testing.T) {
				run("commit", "--allow-empty", "-m", fmt.Sprintf("new reviewed revision %v", failRollback))
				current, err := fs2.Get("synthetic")
				if err != nil {
					t.Fatal(err)
				}
				ready := *current.RemoteGit
				ready.Enabled, ready.Phase, ready.Reason = true, "succeeded", ""
				ready.Request, ready.Journal = "", ""
				if ready.DeploymentRequest == "" || ready.DeploymentJournal != journal {
					t.Fatal("missing real fixture predecessor")
				}
				if err := fs2.SwapRemoteGit("synthetic", ready.Source, current.RemoteGit, &ready); err != nil {
					t.Fatal(err)
				}
				checkedPrior.Store(ready.DeploymentRequest)
				checkedMode.Store(true)
				defer checkedMode.Store(false)
				rollback := &failedGitPreDispatchRollback{RemoteGitStore: fs2}
				if failRollback {
					restarted.gitStore = rollback
				}
				defer func() { restarted.gitStore = fs2 }()
				record, enrollment, lease, err := restarted.acquireDeploymentTarget(ctx, ready.Host, false)
				if err != nil {
					t.Fatal(err)
				}
				boundCtx := context.WithValue(ctx, deploymentEnrollmentKey{}, enrollment)
				fresh, _ := fs2.Get("synthetic")
				binding := lifecycleBinding(fresh, record, enrollment, restarted.deploymentCredentialRevision(boundCtx, record))
				lease.Close()
				// A replaced live owner must be refused before Git capture, even
				// when the reviewed branch is already in the Seen history.
				savedRunner := restarted.git
				marker := filepath.Join(t.TempDir(), "capture-called")
				probe := filepath.Join(t.TempDir(), "git")
				if err = os.WriteFile(probe, []byte(fmt.Sprintf("#!/bin/sh\nprintf hit >> %q\nexit 1\n", marker)), 0700); err != nil {
					t.Fatal(err)
				}
				outsideOwner.Store(true)
				restarted.git = &git.Runner{Binary: probe}
				unseenTip := run("rev-parse", "HEAD")
				for _, seen := range []bool{false, true} {
					tip := unseenTip
					if seen {
						tip = commit
					}
					run("update-ref", "refs/heads/deploy", tip) // Disposable fixture, unchanged tree.
					before := catalogReads.Load()
					denied := restarted.RunGitDeployment(ctx, "synthetic", binding, strings.Repeat("6", 32), func() bool { t.Fatal("outside owner reached dispatch"); return false })
					if denied.Submitted || denied.Unchanged || catalogReads.Load() != before {
						t.Fatal("outside owner captured/staged/claimed unchanged")
					}
					if _, e := os.Stat(marker); !os.IsNotExist(e) {
						t.Fatal("outside owner invoked Git", e)
					}
				}
				run("update-ref", "refs/heads/deploy", unseenTip)
				outsideOwner.Store(false)
				restarted.git = savedRunner
				request := strings.Repeat("7", 32)
				if failRollback {
					request = strings.Repeat("8", 32)
				}
				beforeCalls, applies := 0, checkedCalls.Load()
				result := restarted.RunGitDeployment(ctx, "synthetic", binding, request, func() bool { beforeCalls++; return !failRollback })
				retained := readPolicy()
				if beforeCalls != 1 || retained.Request != request || retained.Journal != journal || retained.Phase != "pending" || result.Error == nil {
					t.Fatalf("lost recovery/error boundary: submitted=%v error=%v before=%d request=%q journal=%q phase=%q", result.Submitted, result.Error, beforeCalls, retained.Request, retained.Journal, retained.Phase)
				}
				if failRollback {
					if result.Submitted || !errors.Is(result.Error, ErrAutomationRecovery) || checkedCalls.Load() != applies || rollback.calls != 1 || rollback.request != request || rollback.journal != journal || rollback.unsent == nil || rollback.unsent.Enabled || rollback.unsent.Phase != "blocked" || rollback.unsent.Reason != "not-admitted" {
						t.Fatal("failed rollback treated as clean or sent", result)
					}
				} else if !result.Submitted || !reflect.DeepEqual(result.Status, agentclient.DeploymentStatus{}) || checkedCalls.Load() != applies+1 {
					t.Fatal("apply error lost or invented receipt", result)
				}
				_ = restarted.RunGitDeployment(ctx, "synthetic", binding, request, func() bool { t.Fatal("uncertain work redispatched"); return true })
				wantApplies := applies
				if !failRollback {
					wantApplies++
				}
				if checkedCalls.Load() != wantApplies {
					t.Fatal("pending checked apply replayed")
				}
				// Incoming grants cannot execute or reconcile a pending owner.
				// Ordinary polling has separate, read-only recovery authority.
				statusReads := checkedStatusCalls.Load()
				restarted.pollGitStack(ctx, "synthetic")
				stillPending := readPolicy()
				if checkedStatusCalls.Load() != statusReads+1 || checkedCalls.Load() != wantApplies || stillPending.Request != request || stillPending.Journal != journal || stillPending.Phase != "pending" || stillPending.Reason != "status-unavailable" {
					t.Fatal("pending request was not read-only and retained after unavailable status")
				}
			})
		}
	})
}
