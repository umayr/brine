package web

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/pkl"
)

// Only the official package's address is made from a request, each version is
// read once, and a version that cannot be read has no data.
func TestEditorSchema(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "pkl")
	// Records what it is asked to import; 9.9.9 cannot be had.
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
for last; do :; done
grep '^import ".*" as dill' "$last" >> "$0.asked"
grep -q 'dill@9\.9\.9' "$last" && exit 1
echo '{"classes":{}}'
`), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.InProcess = &host.ValidateOptions{PklPath: bin, PklCacheDir: dir}
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(nil, runner)})
	get := func(version string) (int, string) {
		w := httptest.NewRecorder()
		h.editor.editorSchema(w, httptest.NewRequest("GET", "/web/editor/schema?version="+version, nil))
		return w.Code, w.Body.String()
	}
	for range 2 {
		if code, body := get("0.23.0"); code != 200 || !strings.Contains(body, `"schema":{"classes":{}}`) {
			t.Fatalf("%d %s", code, body)
		}
		if code, body := get("9.9.9"); code != 200 || strings.Contains(body, `"schema"`) {
			t.Fatalf("%d %s", code, body)
		}
	}
	for _, bad := range []string{"", "1", "1.2", "1.2.3%23", "1.2.3%22", "file:///etc/passwd", "1.2.3/../x", "01.2.3"} {
		if code, _ := get(bad); code != 400 {
			t.Errorf("%q: %d", bad, code)
		}
	}
	asked, err := os.ReadFile(bin + ".asked")
	if err != nil {
		t.Fatal(err)
	}
	want := "import \"" + pkl.VersionURI("0.23.0") + "\" as dill\nimport \"" + pkl.VersionURI("9.9.9") + "\" as dill\n"
	if string(asked) != want {
		t.Fatalf("asked for:\n%s", asked)
	}

	// A release build has its own version built in.
	old := pkl.SchemaURI
	pkl.UseVersion("v3.2.1")
	defer func() { pkl.UseVersion(""); pkl.SchemaURI = old }()
	if _, body := get("3.2.1"); !strings.Contains(body, `"own":true`) || !strings.Contains(body, `"newest":"3.2.1"`) {
		t.Fatal(body)
	}
}

// A version that was read answers while another one is being read.
func TestASchemaThatWasReadWaitsForNone(t *testing.T) {
	var c schemaCache
	c.get("1.0.0", func() ([]byte, error) { return []byte(`{}`), nil })
	reading, done, end := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		c.get("2.0.0", func() ([]byte, error) { close(reading); <-end; return []byte(`{}`), nil })
	}()
	<-reading
	got := make(chan json.RawMessage, 1)
	go func() { got <- c.get("1.0.0", nil) }()
	select {
	case data := <-got:
		if string(data) != `{}` {
			t.Errorf("got %s", data)
		}
	case <-time.After(5 * time.Second):
		t.Error("a version that was read waited for another")
	}
	close(end)
	<-done
}
