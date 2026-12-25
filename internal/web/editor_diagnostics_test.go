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

// Validation and format run in process; a runner without Dill's host package
// answers with an error, which is shown as a failure, never as a valid draft or
// formatted text. Drafts that cannot be checked are refused before any runner.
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
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/engine.sock"
	runner.ResolveStack = func(string) (string, error) { return "test", nil }
	h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, runner)})
	request := func(values url.Values, format bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "test")
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		if format {
			h.editor.stackFmt(w, r)
		} else {
			h.editor.stackValidate(w, r)
		}
		return w
	}
	w := request(url.Values{"pkl_content": {""}, "active_file": {"other.pkl"}}, false)
	if body := w.Body.String(); !strings.Contains(body, "Draft validation failed:") || strings.Contains(body, "Draft validated") {
		t.Fatalf("a draft that could not be checked: %s", body)
	}
	if body := request(url.Values{}, false).Body.String(); !strings.Contains(body, "Saved entrypoint validation failed:") || strings.Contains(body, "validated.") {
		t.Fatalf("a saved entrypoint that could not be checked: %s", body)
	}
	w = request(url.Values{"pkl_content": {"draft"}, "active_file": {"modules/nested.pkl"}}, false)
	if !strings.Contains(w.Body.String(), "Nested module drafts cannot be validated") {
		t.Fatalf("nested validation: %s", w.Body.String())
	}
	w = request(url.Values{"pkl_content": {"draft"}, "active_file": {"modules/nested.pkl"}}, true)
	if w.Code != 422 {
		t.Fatalf("nested format status %d", w.Code)
	}
	w = request(url.Values{"pkl_content": {"x"}, "active_file": {"../evil.pkl"}}, true)
	if w.Code != 422 {
		t.Fatalf("unsafe path status %d", w.Code)
	}
	if w = request(url.Values{"pkl_content": {"x"}, "active_file": {"other.pkl"}}, true); w.Code == 200 {
		t.Fatalf("a format that could not run answered %d %q", w.Code, w.Body.String())
	}
}

// Diagnostics Dill reported are escaped; only entries for the file open in the
// draft editor are buttons.
func TestEditorValidationRendersDillDiagnostics(t *testing.T) {
	h := newHandler(t, Deps{})
	failure := &dill.EvaluatorError{Message: "bad <b>x</b>", Diagnostics: []dill.Diagnostic{
		{File: "other.pkl", Line: 3, Message: "oops <img src=x onerror=1>"},
		{File: "modules/shared.pkl", Line: 7, Message: "referenced from here: y"},
	}}
	render := func(prefix, editorFile string, draft bool) string {
		w := httptest.NewRecorder()
		h.editor.renderValidationFailure(w, prefix, failure, editorFile, draft)
		return w.Body.String()
	}
	draft := render("Draft validation failed:\n", "other.pkl", true)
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
	if other := render("Draft validation failed:\n", "", true); strings.Contains(other, "<button") || !strings.Contains(other, "other.pkl:3") {
		t.Fatalf("entrypoint draft: %s", other)
	}
	saved := render("Saved entrypoint validation failed:\n", "", false)
	if !strings.Contains(saved, "Saved entrypoint validation failed:\nbad &lt;b&gt;x&lt;/b&gt;") || strings.Contains(saved, "<button") || !strings.Contains(saved, "modules/shared.pkl:7") {
		t.Fatalf("saved: %s", saved)
	}
}
