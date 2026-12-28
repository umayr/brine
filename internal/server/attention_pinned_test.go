package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

type pinnedEngine struct {
	quietEngine
	down *bool
}

func (e pinnedEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	if *e.down {
		return nil, errors.New("synthetic engine failure")
	}
	return []engine.ContainerInfo{
		{ID: "c1", Name: "web-app-1", Stack: "web", State: "exited", Status: "Exited (1) 2 minutes ago"},
		{ID: "c2", Name: "stray", State: "dead", Status: "Dead"},
	}, nil
}

// What each role is sent of Needs attention, the Dashboard and the pill is
// pinned, as rendered, with sources that are read and ones that cannot be.
// testdata holds what a person saw: it is not edited to make a change of code
// pass. BRINE_PIN=1 writes it anew, for a change that means to change it.
func TestPinnedAttentionByRole(t *testing.T) {
	t.Parallel()
	f := ssoServerOf(t, auth.OIDCConfig{})
	down := false
	f.s = remake(t, f.s, func(d *Deps) { d.Agent = agent.NewLocalAgent(pinnedEngine{down: &down}, nil) })
	dataDir := f.s.Config.DataDir
	synced := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	testutil.Stacks(t, dataDir,
		&store.Stack{ID: "web", Name: "web", Git: &store.GitSource{SyncError: "authentication required", LastSyncAt: &synced}},
		&store.Stack{ID: "shop", Name: "shop"})
	f.sso(t, "u-a", "alice", "") // waits for a role
	people := []struct {
		name string
		as   principal
	}{{"owner", f.owner}, {"deployer", f.session(t, "sso:y", auth.RoleDeployer)}, {"viewer", f.session(t, "sso:x", auth.RoleViewer)}}

	stamps := regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z| UTC)?`)
	svg := regexp.MustCompile(`(?s)<svg.*?</svg>`)
	class := regexp.MustCompile(` class="[^"]*"`)
	space := regexp.MustCompile(`\s+`)
	condense := func(html string) string {
		if host, err := os.Hostname(); err == nil {
			html = strings.ReplaceAll(html, host, "MACHINE")
		}
		html = stamps.ReplaceAllString(class.ReplaceAllString(svg.ReplaceAllString(html, ""), ""), "TIME")
		html = space.ReplaceAllString(html, " ")
		return strings.TrimSpace(strings.ReplaceAll(html, `role="listitem"`, "\nrole=\"listitem\"")) + "\n"
	}
	var out bytes.Buffer
	show := func(label string) {
		for _, who := range people {
			for _, path := range []string{"/attention", "/web/dashboard", "/web/attention/count"} {
				w := f.get(path, &who.as)
				body := w.Body.String()
				switch {
				case w.Code != http.StatusOK:
					body = ""
				case path == "/attention":
					_, body, _ = strings.Cut(body, `id="attention-queue"`)
					body, _, _ = strings.Cut(body, "</main>")
				case path == "/web/dashboard":
					// The alerts alone: the rest of the page is not this queue's.
					before, after, _ := strings.Cut(body, "ui-head-spacer")
					_, after, _ = strings.Cut(after, `id="headline-behind"`)
					alerts, rest, _ := strings.Cut(after, "host-row")
					_, others, _ := strings.Cut(rest, `id="other-heading"`)
					body = before + alerts + "\n<h2>" + others
				}
				fmt.Fprintf(&out, "== %s, %s %s: %d\n%s", label, who.name, path, w.Code, condense(body))
			}
		}
	}
	show("read")
	// Sources that cannot be read, and settings that are damaged.
	testutil.Write(t, filepath.Join(dataDir, "switches.json"), "{")
	testutil.Write(t, filepath.Join(dataDir, "audit", "audit.log"), "{broken\n")
	down = true
	f.s = remake(t, f.s, func(*Deps) {})
	show("unread")

	path := filepath.Join("testdata", "attention_roles.golden")
	if os.Getenv("BRINE_PIN") != "" {
		testutil.OK(t, os.MkdirAll("testdata", 0o755))
		testutil.OK(t, os.WriteFile(path, out.Bytes(), 0o644))
		return
	}
	want, err := os.ReadFile(path)
	testutil.OK(t, err)
	got, expected := strings.Split(out.String(), "\n"), strings.Split(string(want), "\n")
	for i := range max(len(got), len(expected)) {
		var a, b string
		if i < len(got) {
			a = got[i]
		}
		if i < len(expected) {
			b = expected[i]
		}
		if a != b {
			t.Fatalf("%s differs at line %d:\n got %s\nwant %s", path, i+1, a, b)
		}
	}
}
