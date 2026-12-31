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
	gitpkg "github.com/umayr/brine/internal/git"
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

// realPkl is the Pkl to evaluate with; a test that needs one is skipped without.
func realPkl(t *testing.T) string {
	t.Helper()
	if pkl := os.Getenv("DILL_PKL_PATH"); pkl != "" {
		return pkl
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("Pkl unavailable")
	}
	return pkl
}

// askUsedBy is the answer for a stack.
func askUsedBy(t *testing.T, h *Handler, stack *store.Stack) string {
	t.Helper()
	at, name, _ := strings.Cut(h.at(stack), "/")
	route := chi.NewRouteContext()
	route.URLParams.Add("host", at)
	route.URLParams.Add("name", name)
	r := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.stacks.stackUsedBy(w, r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route)))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

// usedLine is what the answer says above file, or "".
func usedLine(body, file string) string {
	_, rest, found := strings.Cut(body, `data-used-file="`+file+`"`)
	if !found {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "</p>")
	_, rest, _ = strings.Cut(rest, ">")
	return rest
}

func TestStackUsedBy(t *testing.T) {
	t.Parallel()
	pkl := realPkl(t)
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

	ask := func() string { t.Helper(); return askUsedBy(t, h, stack) }
	line := usedLine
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

// A Git stack's plain files have their lines too, at the top and in a folder,
// and an entrypoint that is a link has none: its binds are named from the folder
// it leads to.
func TestStackUsedByOfAGitStack(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	pkl := realPkl(t)
	origin, bare := t.TempDir(), filepath.Join(t.TempDir(), "nas.git")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	recipe := `amends "dill:schema"
name = "monitoring"
services {
  ["prometheus"] {
    image = "busybox"
    mounts {
      ["/etc/prometheus.yml"] { bind = "./prometheus.yml" }
      ["/etc/disk.yml"] { bind = "./rules/disk.yml" }
    }
  }
}
`
	for name, content := range map[string]string{
		"apps/monitoring/compose.pkl":      recipe,
		"apps/monitoring/main/compose.pkl": recipe,
		"apps/monitoring/prometheus.yml":   "global: {}\n",
		"apps/monitoring/rules/disk.yml":   "groups: []\n",
	} {
		file := filepath.Join(origin, name)
		testutil.OK(t, os.MkdirAll(filepath.Dir(file), 0o700))
		testutil.OK(t, os.WriteFile(file, []byte(content), 0o600))
	}
	run("init", "-q", "-b", "main")
	run("add", "-A")
	run("commit", "-qm", "first")
	run("clone", "-q", "--bare", origin, bare)

	st := testutil.Stacks(t, t.TempDir())
	repos := gitpkg.New()
	made, err := gitpkg.CreateStack(t.Context(), st, repos, "", "monitoring", &store.GitSource{URL: "file://" + bare, Branch: "main", Folder: "apps/monitoring"}, "compose.pkl")
	testutil.OK(t, err)
	runner := dill.New()
	runner.ResolveStack = func(string) (store.StackID, string, error) { return made.ID, made.Name, nil }
	runner.InProcess = &host.ValidateOptions{PklPath: pkl}
	h := newHandler(t, Deps{Stacks: st, Git: repos, Agent: agent.NewLocalAgent(hosttest.NewEngine("here"), runner)})

	body := askUsedBy(t, h, made)
	for _, file := range []string{"prometheus.yml", "rules/disk.yml"} {
		if got := usedLine(body, file); got != "Used by <b>prometheus</b>" {
			t.Errorf("%s: %q in %q", file, got, body)
		}
	}

	entrypoint := made.PklPath
	testutil.OK(t, os.Remove(entrypoint))
	testutil.OK(t, os.Symlink("main/compose.pkl", entrypoint))
	if got := askUsedBy(t, h, made); strings.Contains(got, "data-used-file") {
		t.Errorf("a linked entrypoint: %q", got)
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

	if links := h.stacks.serviceLinks(context.Background(), "nas/monitoring", stack); links != nil {
		t.Fatalf("never read: %v", links)
	}
	_, err := h.engines.Read(t.Context(), "h1", fleet.KindContainers)
	testutil.OK(t, err)
	if got, want := h.stacks.serviceLinks(context.Background(), "nas/monitoring", stack)["prometheus"], "/hosts/h1/containers/"+hosttest.ContainerID(web.Name); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	h.engines.Now = func() time.Time { return time.Now().Add(fleet.Fresh) }
	if links := h.stacks.serviceLinks(context.Background(), "nas/monitoring", stack); links != nil {
		t.Fatalf("read long ago: %v", links)
	}
}
