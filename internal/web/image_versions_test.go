package web

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/testutil"
)

func TestReleaseNotesLink(t *testing.T) {
	t.Parallel()
	for source, want := range map[string]string{
		"https://github.com/grafana/grafana":               "https://github.com/grafana/grafana/releases",
		"https://github.com/nginx/docker-nginx.git#main:x": "https://github.com/nginx/docker-nginx/releases",
		"https://github.com/a/b/tree/main/docker?token=x":  "https://github.com/a/b/releases",
		"https://gitlab.com/group/sub/app/-/tree/main":     "https://gitlab.com/group/sub/app/-/releases",
		"https://codeberg.org/forgejo/forgejo":             "https://codeberg.org/forgejo/forgejo/releases",
		"https://git.example.com/app":                      "https://git.example.com/app",
		"https://github.com/":                              "https://github.com/",
		"http://github.com/a/b":                            "",
		"https://user:secret@github.com/a/b":               "",
		"javascript:alert(1)":                              "",
		"git@github.com:a/b.git":                           "",
		"":                                                 "",
	} {
		if got := releaseNotes(source); got != want {
			t.Errorf("%q: %q, want %q", source, got, want)
		}
	}
}

// versionRig is a deployed stack whose web service has a later tag, with the
// recipe as content.
func versionRig(t *testing.T, content func(string) string) (*deployRig, func() string) {
	t.Helper()
	r, _ := updateRig(t, "paired", hosttest.Unchanged())
	r.checks(t, filepath.Join(t.TempDir(), "checks.json"))
	deployOnce(t, r)
	r.host.Newer = []*agentapi.NewerTag{{Step: "minor", Tag: "9.9", Digest: "sha256:next"}}
	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		out, err := r.handler.Stacks.ReadFile("web", stack.EffectiveEntrypoint())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if content != nil {
		testutil.OK(t, r.handler.Stacks.WriteFile("web", stack.EffectiveEntrypoint(), content(read())))
	}
	return r, read
}

const oldImage = `image = "` + webImage + `"`

func askVersion(r *deployRig, header map[string]string, stack, tag string) (int, string, string) {
	w := r.do("POST", "/web/stacks/local/"+stack+"/version", header, url.Values{"service": {"web"}, "tag": {tag}})
	return w.Code, w.Header().Get("HX-Redirect"), w.Body.String()
}

func TestChangeVersionWritesOnlyTheImageString(t *testing.T) {
	t.Parallel()
	recipe := "amends \"x\"\n// kept\nservices {\n  [\"web\"] {\n    " + oldImage + "\n  }\n}\n"
	r, read := versionRig(t, func(string) string { return recipe })
	r.host.Existing = []*agentapi.Container{{Id: strings.Repeat("a", 64), Name: "web-web", Image: webImage, State: "running", Status: "Up 1 hour", Stack: "web"}}
	r.post("/web/stacks/local/web/updates", nil)
	rows := r.do("GET", "/web/stacks/local/web/containers", r.session, nil).Body.String()
	for _, want := range []string{`<span class="sr-only">newer: </span><b>9.9</b>`, `data-newer="9.9"`, "Change version", `aria-label="Change web to 9.9"`, `href="https://github.com/acme/app/releases"`} {
		if !strings.Contains(rows, want) {
			t.Fatalf("missing %q: %s", want, rows)
		}
	}
	if api := r.do("GET", "/api/stacks/local/web/updates", hostsBearer(), nil).Body.String(); !strings.Contains(api, `"tag":"9.9"`) || !strings.Contains(api, `"release_notes":"https://github.com/acme/app/releases"`) {
		t.Fatal(api)
	}
	applies := r.host.Applies
	code, location, body := askVersion(r, r.session, "web", "9.9")
	want := strings.Replace(recipe, webImage, "registry.example.com/team/web:9.9", 1)
	if code != 200 || !strings.HasPrefix(location, r.onHost("/stacks/local/web")) || read() != want {
		t.Fatalf("%d %q %s\n%s", code, location, body, read())
	}
	if r.host.Applies != applies {
		t.Fatal("a change of version deployed")
	}
	stack, _ := r.store.Get("web")
	if v, err := r.handler.Versions.List(t.Context(), stack, 0, 1); err != nil || len(v) != 1 || v[0].How != history.Browser || v[0].Changed != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	// The deploy it was offered for no longer matches the file.
	if _, location, body = askVersion(r, r.session, "web", "9.9"); location != "" || !strings.Contains(body, "change it by hand") || read() != want {
		t.Fatal(location, body)
	}
}

func TestChangeVersionSaysWhereWhenItWillNotWrite(t *testing.T) {
	t.Parallel()
	built := "amends \"x\"\nlocal tag = \"1\"\nimage = \"registry.example.com/team/web:\\(tag)\"\n"
	r, read := versionRig(t, func(string) string { return built })
	r.post("/web/stacks/local/web/updates", nil)
	_, location, body := askVersion(r, r.session, "web", "9.9")
	if location != "" || read() != built || !strings.Contains(body, "compose.pkl:3") || !strings.Contains(body, "registry.example.com/team/web:9.9") {
		t.Fatal(location, body)
	}
}

// followGit makes web a stack of source, with recipe in the checkout it names.
func followGit(t *testing.T, r *deployRig, recipe string, source map[string]any) (checkout string) {
	t.Helper()
	stack, err := r.handler.Stacks.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(stack.PklPath)
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(metas) != 1 {
		t.Fatal(metas, err)
	}
	data, err := os.ReadFile(metas[0])
	var meta map[string]any
	if err != nil || json.Unmarshal(data, &meta) != nil {
		t.Fatal(err)
	}
	meta["git"] = source
	data, _ = json.Marshal(meta)
	checkout = filepath.Join(dir, "repo", "apps", "compose.pkl")
	testutil.OK(t, errors.Join(os.WriteFile(metas[0], data, 0o600), os.MkdirAll(filepath.Dir(checkout), 0o700), os.WriteFile(checkout, []byte(recipe), 0o600)))
	return checkout
}

func TestChangeVersionNeverWritesAGitStack(t *testing.T) {
	t.Parallel()
	recipe := "amends \"x\"\n" + oldImage + "\n"
	r, read := versionRig(t, func(string) string { return recipe })
	r.post("/web/stacks/local/web/updates", nil)
	checkout := followGit(t, r, recipe, map[string]any{"url": "example", "branch": "main", "folder": "apps"})
	_, location, body := askVersion(r, r.session, "web", "9.9")
	after, err := os.ReadFile(checkout)
	if location != "" || err != nil || string(after) != recipe || read() != recipe || !strings.Contains(body, "Commit the change") || !strings.Contains(body, "apps/compose.pkl:2") {
		t.Fatal(location, body, err)
	}
}

// Where the repository allows changes, the version is a pending change of the
// stack, and its files stay as they are.
func TestChangeVersionOfARepositorysStackIsPending(t *testing.T) {
	t.Parallel()
	recipe := "amends \"x\"\n" + oldImage + "\n"
	r, read := versionRig(t, func(string) string { return recipe })
	r.post("/web/stacks/local/web/updates", nil)
	checkout := followGit(t, r, recipe, map[string]any{"url": "example", "branch": "main", "folder": "apps", "repository": "homelab", "read_only": true})
	repo := filepath.Dir(filepath.Dir(checkout))
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.email=t@example.invalid", "-c", "user.name=t", "-c", "commit.gpgsign=false", "commit", "-qm", "c"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	data := filepath.Dir(filepath.Dir(filepath.Dir(repo)))
	service := repos.New(data, r.store, gitpkg.New(), nil, r.handler.Deploys.Lock)
	r.handler.Repos = service
	r.remake(t)
	at := filepath.Join(data, "repositories", "homelab")
	testutil.OK(t, errors.Join(os.MkdirAll(at, 0o700), os.WriteFile(filepath.Join(at, "repository.json"), []byte(`{"id":"homelab","url":"example","branch":"main","allow_changes":true}`), 0o600)))
	_, location, body := askVersion(r, r.session, "web", "9.9")
	after, err := os.ReadFile(checkout)
	if location != r.onHost("/stacks/local/web/change") || err != nil || string(after) != recipe || read() != recipe {
		t.Fatal(location, body, err)
	}
	st, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	change, err := service.Change(st)
	if got := change.Files["compose.pkl"].Text; err != nil || got != strings.Replace(recipe, webImage, "registry.example.com/team/web:9.9", 1) {
		t.Fatal(got, err)
	}
}

func TestChangeVersionRefusals(t *testing.T) {
	t.Parallel()
	recipe := "amends \"x\"\n" + oldImage + "\n"
	r, read := versionRig(t, func(string) string { return recipe })
	r.post("/web/stacks/local/web/updates", nil)
	cookie := r.session["Cookie"]
	for name, header := range map[string]map[string]string{"nobody": nil, "no csrf": {"Cookie": cookie}, "wrong csrf": {"Cookie": cookie, "X-CSRF-Token": "nope"}} {
		if code, location, _ := askVersion(r, header, "web", "9.9"); code == 200 || location != "" {
			t.Fatal(name, code, location)
		}
	}
	if code, location, _ := askVersion(r, r.session, "nosuch", "9.9"); code != 404 || location != "" {
		t.Fatal(code, location)
	}
	// Only what was found is written, whatever is sent.
	if _, location, body := askVersion(r, r.session, "web", `9"`); location != "" || !strings.Contains(body, "no longer offered") {
		t.Fatal(location, body)
	}
	if read() != recipe {
		t.Fatal("a refused request changed the recipe")
	}
}
