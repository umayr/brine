package web

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// Validation and format run in process; a runner without Dill's host package
// answers with an error, which is shown as a failure, never as a valid draft or
// formatted text. Drafts that cannot be checked are refused before any runner.
func TestEditorDraftValidationAndFormat(t *testing.T) {
	t.Parallel()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "test", "saved")
	testutil.OK(t, st.WriteFile("test", "other.pkl", "other"))
	stack, err := st.Get("test")
	if err != nil {
		t.Fatal(err)
	}
	moduleDir := filepath.Join(filepath.Dir(stack.PklPath), "modules")
	testutil.OK(t, os.Mkdir(moduleDir, 0700))
	testutil.Write(t, filepath.Join(moduleDir, "nested.pkl"), "saved")
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/engine.sock"
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "test", "test", nil }
	h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, runner)})
	request := func(values url.Values, format bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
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
	if body := w.Body.String(); !strings.Contains(body, "ui-alert-wrong") || strings.Contains(body, "No problems") {
		t.Fatalf("a draft that could not be checked: %s", body)
	}
	if body := request(url.Values{}, false).Body.String(); !strings.Contains(body, "ui-alert-wrong") || strings.Contains(body, "No problems") {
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

// Diagnostics Dill reported are escaped, and those of the file open in the
// editor name no other file.
func TestEditorValidationRendersDillDiagnostics(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	render := func(failure error, editorFile string) string {
		w := httptest.NewRecorder()
		h.editor.renderValidationFailure(w, failure, editorFile)
		return w.Body.String()
	}
	failure := &dill.EvaluatorError{Message: "bad <b>x</b>", Diagnostics: []dill.Diagnostic{
		{File: "other.pkl", Line: 3, Message: "oops <img src=x onerror=1>"},
		{File: "modules/shared.pkl", Line: 7, Message: "referenced from here: y"},
	}}
	draft := render(failure, "other.pkl")
	for _, want := range []string{
		"bad &lt;b&gt;x&lt;/b&gt;",
		`<span data-problem data-file="" data-line="3">`,
		"oops &lt;img src=x onerror=1&gt;",
		`<li><span data-problem data-file="modules/shared.pkl" data-line="7">`,
		"modules/shared.pkl:7",
	} {
		if !strings.Contains(draft, want) {
			t.Errorf("draft missing %q in %s", want, draft)
		}
	}
	if strings.Contains(draft, "<img") || strings.Contains(draft, "<b>") || strings.Contains(draft, "other.pkl") {
		t.Fatalf("unescaped markup, or the open file named: %s", draft)
	}
	if saved := render(failure, ""); !strings.Contains(saved, "other.pkl:3") || !strings.Contains(saved, "bad &lt;b&gt;x&lt;/b&gt;") {
		t.Fatalf("saved: %s", saved)
	}
	// Without a place, the report's first words stand for it.
	if plain := render(errors.New("pkl eval failed:\n–– Pkl Error ––\nplain <i>words</i>\nmore"), ""); !strings.Contains(plain, `data-line="0"><span class="ui-diag-msg">plain &lt;i&gt;words&lt;/i&gt;</span>`) || !strings.Contains(plain, "more") {
		t.Fatalf("plain: %s", plain)
	}
}

// The editor offers these inside dill.variable("…"), which takes the bare name.
func TestEditorVariableNamesAreAsARecipeAsksForThem(t *testing.T) {
	dir := t.TempDir()
	st := testutil.Stacks(t, dir)
	testutil.Create(t, st, "app", "saved")
	v, err := configvars.New(dir, st)
	testutil.OK(t, err)
	testutil.OK(t, v.Set("app", "TOKEN", "x", false))
	testutil.OK(t, v.Set("", "REGION", "y", false))
	runner := dill.New()
	runner.Variables = v
	h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, runner)})
	if got := h.editor.variableNames(context.Background(), "app"); !slices.Equal(got, []string{"REGION", "TOKEN"}) {
		t.Fatalf("got %v", got)
	}
}

func TestEntrypointIsTheFirstFile(t *testing.T) {
	t.Parallel()
	for _, files := range [][]string{{"compose.pkl", "a.pkl", "z.pkl"}, {"a.pkl", "compose.pkl", "z.pkl"}, {"a.pkl", "z.pkl", "compose.pkl"}} {
		if got := entrypointFirst(files, "compose.pkl"); !slices.Equal(got, []string{"compose.pkl", "a.pkl", "z.pkl"}) {
			t.Errorf("got %v", got)
		}
	}
	if got := entrypointFirst([]string{"a.pkl"}, "gone.pkl"); !slices.Equal(got, []string{"a.pkl"}) {
		t.Errorf("an entrypoint that is gone: %v", got)
	}
}
