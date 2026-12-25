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
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// namedStacks keeps the take-over volumes each call's request carried.
type namedStacks struct {
	fakeHostStacks
	named []string
}

func (f *namedStacks) saw(r *http.Request) HostRun {
	f.named = append(f.named, strings.Join(hostdeploy.TakeOverVolumes(r.Context()), "+"))
	return HostRun{Outcome: "success"}
}

func (f *namedStacks) Run(r *http.Request, _, _, _, _ string) HostRun         { return f.saw(r) }
func (f *namedStacks) RunUp(r *http.Request, _, _ string, _, _ bool) HostRun  { return f.saw(r) }
func (f *namedStacks) RunJob(r *http.Request, _, _, _ string, _ bool) HostRun { return f.saw(r) }
func (f *namedStacks) UpdateApply(r *http.Request, _, _, _ string) HostRun    { return f.saw(r) }
func (f *namedStacks) GoBack(r *http.Request, _, _, _ string, _ bool) HostRun {
	return f.saw(r)
}
func (f *namedStacks) RunRestore(r *http.Request, _, _, _, _, _ string, _, _ bool) HostRun {
	return f.saw(r)
}
func (f *namedStacks) RunAcceptData(r *http.Request, _, _ string, _ []string, _ string, _, _ bool) HostRun {
	return f.saw(r)
}
func (f *namedStacks) UpdatePull(r *http.Request, _, _ string, _ []engine.RegistryPullCredentials, _, _ bool) (HostUpdate, string, string) {
	f.saw(r)
	return HostUpdate{}, "", ""
}

// Every owner route that can be refused for a take-over takes the volumes the
// caller saw in take_over_volumes, and carries none without it.
func TestTakeOverVolumesPerRoute(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create("demo", "x"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("demo", "h1"); err != nil {
		t.Fatal(err)
	}
	fake := &namedStacks{}
	h := stackHandler{whole(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(nil, dill.New()), DeployTimeout: time.Second, Deploys: fake})}
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		fields  string
	}{
		"up":            {h.up, ``},
		"up rollback":   {h.up, `"rollback":true`},
		"update/pull":   {h.updatePull, ``},
		"update":        {h.updateApply, `"request":"r"`},
		"job":           {h.job, `"job":"seed"`},
		"goback":        {h.goBack, `"request":"r"`},
		"restore-data":  {h.restoreData, `"service":"db","snapshot":"s","confirm":"demo"`},
		"accept-data":   {h.acceptData, `"services":["db"],"confirm":"demo"`},
		"accept, fresh": {h.acceptData, `"services":["db"],"confirm":"demo","start_fresh":true`},
	} {
		do := func(extra string) int {
			body := strings.Trim(c.fields+","+extra, ",")
			route := chi.NewRouteContext()
			route.URLParams.Add("name", "demo")
			r := httptest.NewRequest("POST", "/", strings.NewReader("{"+body+"}")).WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, route))
			w := httptest.NewRecorder()
			c.handler(w, r)
			return w.Code
		}
		fake.named = nil
		if a, b := do(``), do(`"take_over_volumes":["b","a"]`); a != 200 || b != 200 || strings.Join(fake.named, ",") != ",a+b" {
			t.Errorf("%s: %d %d named %q", name, a, b, fake.named)
		}
		fake.named = nil
		for _, bad := range []string{`"take_over_volumes":"a"`, `"take_over_volumes":true`, `"take_over":true`} {
			if code := do(bad); code != 400 || len(fake.named) != 0 {
				t.Errorf("%s %s: %d %q", name, bad, code, fake.named)
			}
		}
	}
}
