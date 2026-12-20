package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// The API puts, lists, describes and downloads a file that is not text without
// ever showing its bytes as JSON or as a page.
func TestAPIKeepsAndServesBinaryFiles(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("demo", "value = 1"); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	MountObservingSourceSaves(r, nil, st, nil, nil, httpx.Timeouts{}, 0, func(*http.Request) (func(string) store.SourceCheckpointStatus, func()) {
		return func(string) store.SourceCheckpointStatus { return "" }, func() {}
	})
	do := func(method, path, ct string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}
	if w := do("PUT", "/api/stacks/demo/files/certs%2Fserver.p12", "application/octet-stream", data); w.Code != 204 {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	w := do("GET", "/api/stacks/demo/files", "", nil)
	if !strings.Contains(w.Body.String(), "certs/server.p12") {
		t.Fatalf("list: %s", w.Body.String())
	}
	w = do("GET", "/api/stacks/demo/files/certs%2Fserver.p12", "", nil)
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["binary"] != true || got["size"] != float64(256) || got["content"] != nil {
		t.Fatalf("describe: %d %s", w.Code, w.Body.String())
	}
	w = do("GET", "/api/stacks/demo/files/certs%2Fserver.p12?raw=1", "", nil)
	if !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("raw: %d %v", w.Code, w.Header())
	}
	for _, p := range []string{"x.pkl", "meta.json", "conf%2F..%2Fx.bin"} {
		if w := do("PUT", "/api/stacks/demo/files/"+p, "application/octet-stream", data); w.Code != 400 {
			t.Errorf("put %s: %d", p, w.Code)
		}
	}
	if w := do("PUT", "/api/stacks/demo/files/big.bin", "application/octet-stream", make([]byte, 5<<20)); w.Code == 204 {
		t.Errorf("an oversize put was kept")
	}
	// A JSON save still refuses text that is not text.
	if w := do("PUT", "/api/stacks/demo/files/certs%2Fserver.p12", "application/json", []byte(`{"content":"\u0000x"}`)); w.Code != 400 {
		t.Errorf("json save over binary: %d", w.Code)
	}
	if w := do("DELETE", "/api/stacks/demo/files/certs%2Fserver.p12", "", nil); w.Code != 204 {
		t.Errorf("delete: %d", w.Code)
	}
}
