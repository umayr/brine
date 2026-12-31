package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const usedRecipe = `amends "dill:schema"
import "defaults.pkl"
name = "monitoring"
services {
  ["prometheus"] {
    image = defaults.image
    mounts {
      ["/etc/prometheus/prometheus.yml"] { bind = "./prometheus.yml" }
      ["/etc/prometheus/rules"] { bind = "./rules" }
      ["/etc/extra"] { bind = "./\(read("env:DILL_VAR_EXTRA"))" }
    }
  }
  ["grafana"] { image = defaults.image; mounts { ["/etc/rules"] { bind = "./rules" } } }
  ["exporter"] { image = defaults.image; mounts { ["/etc/e"] { bind = "./exporter.yml" } } }
}
jobs {
  ["cleanup"] {
    image = defaults.image
    command { "true" }
    mounts { ["/c"] { bind = "./prometheus.yml" } }
  }
}
`

func TestStackUsedBy(t *testing.T) {
	t.Parallel()
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		var err error
		if pkl, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	// Pkl, keeping count of what it was asked to do.
	bin := filepath.Join(t.TempDir(), "pkl")
	testutil.OK(t, os.WriteFile(bin, []byte("#!/bin/sh\necho \"$1\" >> \"$0.ran\"\nexec '"+pkl+"' \"$@\"\n"), 0o700))
	runs := func() int {
		ran, _ := os.ReadFile(bin + ".ran")
		return strings.Count(string(ran), "\n")
	}

	st := testutil.Stacks(t, "")
	testutil.Create(t, st, "monitoring", usedRecipe)
	for name, content := range map[string]string{
		"defaults.pkl":   "image = \"busybox\"\n",
		"prometheus.yml": "global: {}\n",
		"rules/disk.yml": "groups: []\n",
		"exporter.yml":   "a: 1\n",
		"extra.yml":      "b: 2\n",
		"old-rules.yml":  "groups: []\n",
	} {
		testutil.OK(t, st.WriteEditorFile("monitoring", name, content))
	}
	variables, err := configvars.New(t.TempDir(), st)
	testutil.OK(t, err)
	testutil.OK(t, variables.Set("monitoring", "EXTRA", "nothing", false))
	runner := dill.New()
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "monitoring", "monitoring", nil }
	runner.InProcess = &host.ValidateOptions{PklPath: bin}
	runner.Variables = variables

	container := func(service, name string) engine.ContainerInfo {
		return engine.ContainerInfo{Name: name, Stack: "monitoring", State: "running", Labels: map[string]string{"dill.service": service}}
	}
	eng := hosttest.NewEngine("here",
		container("prometheus", "monitoring-prometheus"),
		container("grafana", "monitoring-grafana-1"), container("grafana", "monitoring-grafana-2"))
	h := newHandler(t, Deps{Stacks: st, Agent: agent.NewLocalAgent(eng, runner)})
	var held error
	runner.Held = func(store.StackID) error { return held }
	stack, err := st.Get("monitoring")
	testutil.OK(t, err)

	ask := func() string {
		t.Helper()
		route := chi.NewRouteContext()
		route.URLParams.Add("host", "local")
		route.URLParams.Add("name", "monitoring")
		r := httptest.NewRequest("GET", "/", nil)
		w := httptest.NewRecorder()
		h.stacks.stackUsedBy(w, r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route)))
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	line := func(body, file string) string {
		_, rest, found := strings.Cut(body, `data-used-file="`+file+`"`)
		if !found {
			return ""
		}
		rest, _, _ = strings.Cut(rest, "</p>")
		_, rest, _ = strings.Cut(rest, ">")
		return rest
	}
	link := func(href, name string) string { return `<a href="` + href + `">` + name + `</a>` }
	plain := func(name string) string { return `<b>` + name + `</b>` }
	of := "/containers/" + hosttest.ContainerID("monitoring-prometheus")
	several := stackHref(h.at(stack)) + "?tab=overview"

	// Before the containers were read nothing leads anywhere.
	if got := line(ask(), "prometheus.yml"); got != "Used by "+plain("prometheus")+", "+plain("job cleanup") {
		t.Fatalf("unknown containers: %q", got)
	}
	_, err = h.engines.Read(t.Context(), "local", fleet.KindContainers)
	testutil.OK(t, err)
	before := runs()
	body := ask()
	for file, want := range map[string]string{
		"prometheus.yml": "Used by " + link(of, "prometheus") + ", " + plain("job cleanup"),
		"rules/disk.yml": "Used by " + link(several, "grafana") + ", " + link(of, "prometheus"),
		"exporter.yml":   "Used by " + plain("exporter"),
		"defaults.pkl":   "Used by " + plain("compose.pkl"),
		// Nothing is said of the entrypoint, nor of a file that no one is known to use.
		"compose.pkl":   "",
		"extra.yml":     "",
		"old-rules.yml": "",
	} {
		if got := line(body, file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
	if strings.Contains(body, "Not used") {
		t.Error("said that a file is not used")
	}
	if runs() != before {
		t.Error("evaluated again with the source unchanged")
	}

	// A variable can change what is bound.
	testutil.OK(t, variables.Set("monitoring", "EXTRA", "extra.yml", false))
	if got := line(ask(), "extra.yml"); got != "Used by "+link(of, "prometheus") || runs() == before {
		t.Errorf("after a variable changed: %q", got)
	}
	// So can the files.
	testutil.OK(t, st.WriteEditorFile("monitoring", "compose.pkl", strings.Replace(usedRecipe, `bind = "./exporter.yml"`, `bind = "/etc/exporter.yml"`, 1)))
	if got := line(ask(), "exporter.yml"); got != "" {
		t.Errorf("an absolute bind: %q", got)
	}

	// Source that may not be evaluated is not, though it was before.
	held = os.ErrPermission
	before = runs()
	if got := ask(); strings.Contains(got, "data-used-file") || runs() != before {
		t.Errorf("held source: %q", got)
	}
	held = nil

	// A recipe that does not evaluate says nothing, and is not tried again.
	testutil.OK(t, st.WriteEditorFile("monitoring", "compose.pkl", "amends \"dill:schema\"\nnope\n"))
	if got := ask(); strings.Contains(got, "data-used-file") {
		t.Errorf("a broken recipe: %q", got)
	}
	before = runs()
	if got := ask(); strings.Contains(got, "data-used-file") || runs() != before {
		t.Errorf("a broken recipe, again: %q", got)
	}
}

// A stack on a paired host leads to its containers there, and nowhere once what
// was last read of them is old.
func TestStackUsedByLinksOnAHost(t *testing.T) {
	t.Parallel()
	web := engine.ContainerInfo{Name: "monitoring-prometheus", Stack: "monitoring", State: "running", Labels: map[string]string{"dill.service": "prometheus"}}
	eng := hosttest.NewEngine("nas", web)
	h := newHandler(t, Deps{})
	h.engines = fleet.New(&hosttest.DeployDir{Listed: []hosts.Host{{ID: "h1", Name: "nas", Connected: true}}})
	h.engines.Engine = func(string) engine.Engine { return eng }
	stack := &store.Stack{Name: "monitoring", Host: "h1"}

	if links := h.stacks.serviceLinks("nas/monitoring", stack); links != nil {
		t.Fatalf("never read: %v", links)
	}
	_, err := h.engines.Read(t.Context(), "h1", fleet.KindContainers)
	testutil.OK(t, err)
	if got, want := h.stacks.serviceLinks("nas/monitoring", stack)["prometheus"], "/hosts/h1/containers/"+hosttest.ContainerID(web.Name); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	h.engines.Now = func() time.Time { return time.Now().Add(fleet.Fresh) }
	if links := h.stacks.serviceLinks("nas/monitoring", stack); links != nil {
		t.Fatalf("read long ago: %v", links)
	}
}
