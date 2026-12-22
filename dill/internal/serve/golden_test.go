package serve

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/golden"
)

type goldenSource struct{ err error }

func (s goldenSource) ListStack(context.Context, string) ([]string, error) {
	return []string{"demo_web", "demo_db"}, s.err
}
func (goldenSource) ServiceStatus(_ context.Context, name string) (*core.ContainerStatus, error) {
	if name == "demo_db" {
		return nil, errors.New("SERVE_SENTINEL")
	}
	return &core.ContainerStatus{Name: name, ID: "0123456789ab", State: "running", Status: "Up 5 minutes", Image: "example/web:1", Ports: []string{"0.0.0.0:8080->80/tcp"}}, nil
}

func TestServeGoldens(t *testing.T) {
	set := golden.Open(t, "serve")
	base := t.TempDir()
	root, records := filepath.Join(base, "root"), filepath.Join(base, "records")
	for _, dir := range []string{root, records} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stager, err := NewCataloguedStager(root, records)
	if err != nil {
		t.Fatal(err)
	}
	defer stager.Close()
	api := API{Source: goldenSource{}, Stack: "demo", Engine: "docker"}
	staging := API{Source: goldenSource{}, Stack: "demo", Engine: "docker", Stager: stager}

	stageID := strings.Repeat("1", 32)
	call := func(name string, api API, method, path, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(name, w.Code, w.Body.String())
		}
		set.Check(name, golden.Pin(w.Body.Bytes(), "stage_id", stageID))
		return w.Body.Bytes()
	}
	call("health.json", api, "GET", "/v1/health", "", 200)
	call("health-staging.json", staging, "GET", "/v1/health", "", 200)
	call("status.json", api, "GET", "/v1/status", "", 200)

	content := []byte("// synthetic\n")
	sum := sha256.Sum256(content)
	upload := fmt.Sprintf(`{"schema":"dill.snapshot.v1","entrypoint":"compose.pkl","files":[{"path":"compose.pkl","bytes":"%s","length":%d,"sha256":"%s"}]}`, base64.StdEncoding.EncodeToString(content), len(content), hex.EncodeToString(sum[:]))
	// The stage ID is random, so read it back before pinning.
	r := httptest.NewRequest("POST", "/v1/snapshots", strings.NewReader(upload))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	staging.ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	set.Check("snapshot-staged-201.json", golden.Pin(w.Body.Bytes(), "stage_id", stageID))
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	call("snapshot-manifest.json", staging, "GET", "/v1/snapshots/"+strings.TrimPrefix(entries[0].Name(), "snapshot-"), "", 200)

	call("error-invalid-request-400.json", api, "GET", "/v1/status?all=1", "", 400)
	call("error-unknown-operation-404.json", api, "GET", "/v1/unknown", "", 404)
	call("error-method-not-allowed-405.json", api, "DELETE", "/v1/status", "", 405)
	call("error-engine-502.json", API{Source: goldenSource{errors.New("SERVE_SENTINEL")}, Stack: "demo", Engine: "docker"}, "GET", "/v1/status", "", 502)
	call("error-timeout-504.json", API{Source: goldenSource{context.DeadlineExceeded}, Stack: "demo", Engine: "docker"}, "GET", "/v1/status", "", 504)
	call("error-stage-unknown-404.json", staging, "GET", "/v1/snapshots/"+strings.Repeat("f", 32), "", 404)
	call("error-invalid-upload-400.json", staging, "POST", "/v1/snapshots", "{}", 400)
	stager.slot <- struct{}{}
	call("error-busy-429.json", staging, "POST", "/v1/snapshots", upload, 429)
	<-stager.slot
}
