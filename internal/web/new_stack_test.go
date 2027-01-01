package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/testutil"
)

// Every app of Brine's own has an icon Brine has. Another's may only name one:
// anything else shows the app's first letter.
func TestAppIcons(t *testing.T) {
	t.Parallel()
	for _, app := range catalog.Builtin() {
		if newAppTile(app.Name, "", app.Icon, "").Icon == "" {
			t.Errorf("%s: no icon %q", app.ID, app.Icon)
		}
	}
	for _, recipe := range recipes.All() {
		if newAppTile(recipe.Title, "", recipe.Icon, "").Icon == "" {
			t.Errorf("%s: no icon %q", recipe.ID, recipe.Icon)
		}
	}
	for _, name := range []string{"", "no-such-icon", "https://example.invalid/logo.svg", "<svg>"} {
		if tile := newAppTile("übung", "", name, ""); tile.Icon != "" || tile.Letter != "Ü" {
			t.Errorf("%q: %+v", name, tile)
		}
	}
}

func TestEngineHelpTellsTheCasesApart(t *testing.T) {
	t.Parallel()
	dial := func(err error) error { return os.NewSyscallError("connect", err) }
	for _, tc := range []struct {
		name, kind       string
		local, contained bool
		err              error
		level, do, lines string
	}{
		{"missing in a container", "docker", true, true, dial(syscall.ENOENT), levelWrong, "Give Brine Docker's socket", "-v /run/x.sock:/run/x.sock"},
		{"missing", "podman", true, false, dial(syscall.ENOENT), levelWrong, "Install Podman", startEngine("podman", "/run/x.sock")},
		{"denied in a container", "docker", true, true, dial(syscall.EACCES), levelWrong, "Give its container the group", "stat -c %g /run/x.sock"},
		{"denied", "docker", true, false, dial(syscall.EACCES), levelWrong, "Put the user that runs Brine in the group", ""},
		{"not running", "docker", true, true, dial(syscall.ECONNREFUSED), levelWrong, "Docker is not running", startEngine("docker", "/run/x.sock")},
		{"silent", "docker", true, false, context.DeadlineExceeded, levelUnknown, "did not take the connection in time", ""},
		{"opens and gives no list", "podman", true, false, nil, levelUnknown, "gave no list of containers", ""},
		{"not a socket", "docker", false, false, nil, levelWrong, "Check that Docker runs", ""},
	} {
		help := engineHelpFor(tc.kind, "/run/x.sock", tc.local, tc.contained, tc.err)
		if help.Level != tc.level || !strings.Contains(help.Do, tc.do) || help.Lines != tc.lines || (help.Tried == "") != (tc.err == nil) {
			t.Errorf("%s: %+v", tc.name, help)
		}
	}
}

// With no stacks the Dashboard asks what to run.
func TestFirstStart(t *testing.T) {
	t.Parallel()
	r := recipeRig(t)
	const question = "What do you want to run?"
	if strings.Contains(r.page("/"), question) {
		t.Fatal("asked with a stack there")
	}
	testutil.OK(t, r.store.Delete("web"))
	page := r.page("/")
	for _, want := range []string{question, "Jellyfin", `data-way="compose"`, `data-way="git"`, `data-way="pkl"`, `aria-current="page"`} {
		if !strings.Contains(page, want) {
			t.Errorf("first start lacks %q", want)
		}
	}
}

// Without its engine the first page says what to do about it, already open, and
// nothing of what the engine's client answered.
func TestNoEngine(t *testing.T) {
	t.Parallel()
	const private = "private backend connection detail"
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(dashboardEngine{containerErr: errors.New(private)}, dill.New())})
	for path, show := range map[string]http.HandlerFunc{"/": h.home.dashboard, "/stacks/new": h.stacks.stackNew} {
		w := httptest.NewRecorder()
		show(w, httptest.NewRequest(http.MethodGet, path, nil))
		body, first := w.Body.String(), path == "/"
		open := strings.Contains(body, `aria-expanded="true" aria-controls="engine-help"`)
		if !strings.Contains(body, "Docker not reachable") || strings.Contains(body, private) || open != first || strings.Contains(body, `id="new-apps"`) == first {
			t.Errorf("%s: %s", path, body)
		}
	}
}

// Another's catalog may label its inputs as it likes.
func TestAppFormNamesWhatItKeepsClosed(t *testing.T) {
	t.Parallel()
	var form appForm
	for _, label := range []string{"Port", "SMTP host", ", odd", "Élan", "É"} {
		form.More = append(form.More, newAppField("app", catalog.Input{Name: "x", Label: label}, ""))
	}
	for shown, want := range map[int]string{2: "Name, port, SMTP host", 5: "Name, port, SMTP host and 3 more"} {
		if got := (appForm{More: form.More[:shown]}).MoreLabel(); got != want {
			t.Errorf("%d: got %q, want %q", shown, got, want)
		}
	}
	for i, want := range []string{"Name, , odd", "Name, élan", "Name, é"} {
		if got := (appForm{More: form.More[2+i : 3+i]}).MoreLabel(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if field := newAppField("app", catalog.Input{Label: "Admin password, at least 6 characters"}, ""); field.Label != "Admin password" || field.Help != "At least 6 characters." {
		t.Errorf("got %+v", field)
	}
}
