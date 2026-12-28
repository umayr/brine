package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackActionsRejectInvalidOptionsWithoutMutation(t *testing.T) {
	t.Parallel()
	for _, action := range []struct {
		method, path, option string
	}{
		{http.MethodDelete, "/api/stacks/local/demo", "remove_containers"},
		{http.MethodDelete, "/api/stacks/local/demo", "confirm"},
		{http.MethodPost, "/api/stacks/local/demo/teardown", "confirm"},
	} {
		t.Run(action.method+" "+action.option, func(t *testing.T) {
			router, st, sourceChecks := newStackActionTestRouter(t)
			const want = `{"error":"invalid request body"}`
			wrongType := `"false"`
			if action.option == "confirm" {
				wrongType = `false`
			}
			for _, tc := range []struct{ name, body string }{
				{"truncated", "{"},
				{"wrong option type", fmt.Sprintf(`{%q:%s}`, action.option, wrongType)},
				{"null option", fmt.Sprintf(`{%q:null}`, action.option)},
				{"unknown option", `{"unknown":false}`},
				{"misspelled option", fmt.Sprintf(`{%q:false}`, action.option+"s")},
				{"wrong case", fmt.Sprintf(`{%q:false}`, strings.ToUpper(action.option))},
				{"extra option", fmt.Sprintf(`{%q:false,"unknown":false}`, action.option)},
				{"repeated option", fmt.Sprintf(`{%q:false,%q:false}`, action.option, action.option)},
				{"escaped repeated option", fmt.Sprintf(`{%q:false,"\u%04x%s":false}`, action.option, action.option[0], action.option[1:])},
				{"trailing comma", fmt.Sprintf(`{%q:false,}`, action.option)},
				{"array", "[]"},
				{"null", "null"},
				{"second value", "{} {}"},
				{"trailing garbage", "{} trailing"},
				{"oversized trailing value", `{} "` + strings.Repeat("a", maxStackActionOptionsBytes) + `"`},
				{"oversized trailing whitespace", "{}" + strings.Repeat(" ", maxStackActionOptionsBytes)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					w := &deadlineRecorder{httptest.NewRecorder()}
					router.ServeHTTP(w, httptest.NewRequest(action.method, action.path, strings.NewReader(tc.body)))
					if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != want {
						t.Errorf("response = %d %q, want 400 %s", w.Code, w.Body.String(), want)
					}
					if *sourceChecks != 0 {
						t.Errorf("unexpected Dill teardown attempts: %d", *sourceChecks)
					}
					if content, err := st.ReadPkl("demo"); err != nil || content != stackActionTestRecipe {
						t.Errorf("stack source changed: ReadPkl = %q, %v", content, err)
					}
				})
			}
		})
	}
}

func TestStackActionsAcceptOptionalOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body func(option string) io.Reader
	}{
		{"omitted", func(string) io.Reader { return nil }},
		{"whitespace", func(string) io.Reader { return strings.NewReader(" \n\t\r") }},
		{"empty object", func(string) io.Reader { return strings.NewReader("{}") }},
		{"explicit false", func(option string) io.Reader {
			return strings.NewReader(fmt.Sprintf("{%q:false}\n", option))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, st, _ := newStackActionTestRouter(t)
			w := &deadlineRecorder{httptest.NewRecorder()}
			router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/stacks/local/demo", tc.body("remove_containers")))
			if w.Code != http.StatusNoContent {
				t.Errorf("delete status = %d, want 204", w.Code)
			}
			if _, err := st.Get("demo"); !errors.Is(err, store.ErrStackNotFound) {
				t.Errorf("stack was not deleted: Get error = %v", err)
			}
		})
	}
}

func TestTeardownRequiresExactStackConfirmationBeforeAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body     string
		status, checks int
	}{
		{"omitted", "", http.StatusConflict, 0},
		{"empty object", `{}`, http.StatusConflict, 0},
		{"wrong stack", `{"confirm":"another"}`, http.StatusConflict, 0},
		{"wrong case", `{"confirm":"DEMO"}`, http.StatusConflict, 0},
		{"extra whitespace", `{"confirm":"demo "}`, http.StatusConflict, 0},
		{"force unsupported", `{"confirm":"demo","force":true}`, http.StatusBadRequest, 0},
		{"prior force request", `{"force":true}`, http.StatusBadRequest, 0},
		// Past the name check, with Brine's own agent off, nothing runs.
		{"exact", `{"confirm":"demo"}`, http.StatusServiceUnavailable, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, _, sourceChecks := newStackActionTestRouter(t)
			w := &deadlineRecorder{httptest.NewRecorder()}
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/stacks/local/demo/teardown", strings.NewReader(tc.body)))
			if w.Code != tc.status || *sourceChecks != tc.checks {
				t.Fatalf("teardown status %d, source checks %d; want %d and %d", w.Code, *sourceChecks, tc.status, tc.checks)
			}
		})
	}
}

const stackActionTestRecipe = "engine = \"docker\"\n"

func newStackActionTestStore(t *testing.T) *store.FSStore {
	t.Helper()
	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "demo", stackActionTestRecipe)
	return st
}

func newStackActionTestRouter(t *testing.T) (*chi.Mux, *store.FSStore, *int) {
	t.Helper()
	st := newStackActionTestStore(t)
	sourceChecks := 0
	runner := dill.New()
	runner.CheckSource = func(string) error {
		sourceChecks++
		return errors.New("synthetic source guard prevents runtime execution")
	}
	router := chi.NewRouter()
	mount(t, router, Deps{LocalOff: "Brine's own agent did not start", Agent: agent.NewLocalAgent(stackInventoryEngine{}, runner), Stacks: st})
	return router, st, &sourceChecks
}
