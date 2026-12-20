package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// A request that still carries a plan tag is refused before anything is sent:
// no tag can be checked, so it is never ignored.
func TestPlanTagIsRefusedBeforeExecution(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "config {}"); err != nil {
		t.Fatal(err)
	}
	fake := &fakeHostStacks{run: HostRun{Outcome: "success", RequestID: "abc"}}
	h := stackHandler{store: st, agent: agent.NewLocalAgent(nil, dill.New()), deployTimeout: time.Second, hosts: fake, localDeploys: true}
	route := chi.NewRouteContext()
	route.URLParams.Add("name", "demo")
	do := func(tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", nil).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
		if tag != "" {
			r.Header.Set(planTagHeader, tag)
		}
		w := httptest.NewRecorder()
		h.lifecycle(w, r, "up")
		return w
	}
	if w := do("tag"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "plan tag cannot be checked") || len(fake.calls) != 0 {
		t.Fatalf("tagged: %d %s calls=%v", w.Code, w.Body.String(), fake.calls)
	}
	if w := do(""); w.Code != 200 || len(fake.calls) != 1 {
		t.Fatalf("untagged: %d %s calls=%v", w.Code, w.Body.String(), fake.calls)
	}
}

func TestAPIStackMetadataOmitsPrivateLineage(t *testing.T) {
	st := &store.Stack{Name: "demo", Entrypoint: "compose.pkl", SourceHistory: &store.SourceLineage{Identity: "private"}}
	if stackReadMetadata(st).SourceHistory != nil || st.SourceHistory == nil {
		t.Fatal("history exposed or stored metadata modified")
	}
}
