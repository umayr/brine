package web

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

func TestEditorDraftValidationAndFormat(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("test", "saved"); err != nil {
		t.Fatal(err)
	}
	if err = st.WriteFile("test", "other.pkl", "other"); err != nil {
		t.Fatal(err)
	}
	stack, err := st.Get("test")
	if err != nil {
		t.Fatal(err)
	}
	moduleDir := filepath.Join(filepath.Dir(stack.PklPath), "modules")
	if err := os.Mkdir(moduleDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "nested.pkl"), []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	binary := filepath.Join(dir, "dill")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + log + "'\ncat > '" + log + ".stdin'\ncase \" $* \" in *\" validate \"*) printf '%s' '{\"valid\":false,\"error\":\"bad <source>\\nline 2\"}';; *) echo formatted;; esac\n"
	if err = os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New(binary)
	runner.Engine = "docker"
	runner.Socket = "/synthetic/engine.sock"
	runner.ResolveStack = func(string) (string, error) { return "test", nil }
	h := &Handler{store: st, agent: agent.NewLocalAgent(nil, runner)}
	request := func(values url.Values, format bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "test")
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		if format {
			h.stackFmt(w, r)
		} else {
			h.stackValidate(w, r)
		}
		return w
	}
	w := request(url.Values{"pkl_content": {""}, "active_file": {"other.pkl"}}, false)
	if !strings.Contains(w.Body.String(), "bad &lt;source&gt;\nline 2") {
		t.Fatalf("diagnostic: %s", w.Body.String())
	}
	args, _ := os.ReadFile(log)
	input, _ := os.ReadFile(log + ".stdin")
	if !strings.Contains(string(args), "other.pkl\n-p\ntest\n--engine\ndocker\n--engine-socket\n/synthetic/engine.sock\nvalidate\n--stdin") || len(input) != 0 {
		t.Fatalf("args %q input %q", args, input)
	}
	w = request(url.Values{"pkl_content": {"draft"}, "active_file": {"modules/nested.pkl"}}, false)
	if !strings.Contains(w.Body.String(), "Nested module drafts cannot be validated") {
		t.Fatalf("nested validation: %s", w.Body.String())
	}
	argsAfter, _ := os.ReadFile(log)
	if string(argsAfter) != string(args) {
		t.Fatal("nested validation invoked Dill")
	}
	w = request(url.Values{"pkl_content": {"draft"}, "active_file": {"modules/nested.pkl"}}, true)
	if w.Code != 422 {
		t.Fatalf("nested format status %d", w.Code)
	}
	argsAfter, _ = os.ReadFile(log)
	if string(argsAfter) != string(args) {
		t.Fatal("nested format invoked Dill")
	}
	w = request(url.Values{"pkl_content": {"x"}, "active_file": {"../evil.pkl"}}, true)
	if w.Code != 422 {
		t.Fatalf("unsafe path status %d", w.Code)
	}
	w = request(url.Values{"pkl_content": {"x"}, "active_file": {"other.pkl"}}, true)
	if w.Code != 200 || w.Body.String() != "formatted\n" {
		t.Fatalf("format: %d %q", w.Code, w.Body.String())
	}
}

func TestEditorValidationRendersDillDiagnostics(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("test", "saved"); err != nil {
		t.Fatal(err)
	}
	if err = st.WriteFile("test", "other.pkl", "other"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "dill")
	body := `{"valid":false,"kind":"evaluator_failure","error":"bad <b>x</b>","diagnostics":[` +
		`{"file":"other.pkl","line":3,"message":"oops <img src=x onerror=1>"},` +
		`{"file":"modules/shared.pkl","line":7,"message":"referenced from here: y"}]}`
	if err = os.WriteFile(binary, []byte("#!/bin/sh\ncat >/dev/null\nprintf '%s' '"+body+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New(binary)
	runner.Engine = "docker"
	runner.Socket = "/synthetic/engine.sock"
	runner.ResolveStack = func(string) (string, error) { return "test", nil }
	h := &Handler{store: st, agent: agent.NewLocalAgent(nil, runner)}
	post := func(values url.Values) string {
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "test")
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.stackValidate(w, r)
		return w.Body.String()
	}
	draft := post(url.Values{"pkl_content": {"x"}, "active_file": {"other.pkl"}})
	for _, want := range []string{
		"Draft validation failed:\nbad &lt;b&gt;x&lt;/b&gt;",
		`<button type="button" class="ui-diag-item" data-diag-line="3" data-diag-col="0">`,
		"other.pkl:3",
		"oops &lt;img src=x onerror=1&gt;",
		`<li class="ui-diag-item"><code class="ui-diag-loc">modules/shared.pkl:7</code>`,
	} {
		if !strings.Contains(draft, want) {
			t.Errorf("draft missing %q in %s", want, draft)
		}
	}
	if strings.Contains(draft, "<img") || strings.Contains(draft, "<b>") || strings.Count(draft, "<button") != 1 {
		t.Fatalf("unescaped or extra markup: %s", draft)
	}
	// A draft of another file is not marked in the editor: no button.
	if other := post(url.Values{"pkl_content": {"x"}, "active_file": {""}}); strings.Contains(other, "<button") || !strings.Contains(other, "other.pkl:3") {
		t.Fatalf("entrypoint draft: %s", other)
	}
	saved := post(url.Values{})
	if !strings.Contains(saved, "Saved entrypoint validation failed:\nbad &lt;b&gt;x&lt;/b&gt;") || strings.Contains(saved, "<button") || !strings.Contains(saved, "modules/shared.pkl:7") {
		t.Fatalf("saved: %s", saved)
	}
}
