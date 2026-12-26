package hosts

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/testutil"
)

// Nothing listens here.
const unreachable = "http://127.0.0.1:1"

// What a paired agent allows once it has a new join code that no Brine accepts.
func TestAccessAfterANewJoinCode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		paired, asked, want   agentapi.Access
		url                   string // in the new code; empty for this Brine's
		refused, anotherBrine bool
	}{
		"lower, Brine not reachable": {paired: deploy, asked: readOnly, want: readOnly, url: unreachable},
		"lower, code refused":        {paired: deploy, asked: readOnly, want: readOnly, refused: true},
		"higher, not reachable":      {paired: readOnly, asked: deploy, want: readOnly, url: unreachable},
		"lower, another Brine":       {paired: deploy, asked: readOnly, want: deploy, url: unreachable, anotherBrine: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := openManager(t, t.TempDir())
			ts := httptest.NewServer(m)
			defer ts.Close()
			agentDir := t.TempDir()
			_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", c.paired))
			testutil.Eventually(t, "the host is described", described(m, "nas"))
			id := m.List()[0].ID
			stop()

			issuer, url := m, ts.URL
			if c.anotherBrine {
				issuer = openManager(t, t.TempDir())
			}
			if c.url != "" {
				url = c.url
			}
			code := join(t, issuer, url, "nas", c.asked)
			if c.refused {
				m.mu.Lock()
				clear(m.joins)
				m.mu.Unlock()
			}

			// The code takes effect, or not, before anything connects.
			a, err := agentlink.OpenAgent(agentDir, code, t.Logf)
			if err != nil {
				t.Fatal(err)
			}
			if a.Access() != c.want {
				t.Fatalf("access before connecting: %v, want %v", a.Access(), c.want)
			}

			// And stays so on later starts, with the same code and without one.
			for _, next := range []string{code, code, ""} {
				testutil.Eventually(t, "the host is disconnected", func() bool { return !m.List()[0].Connected })
				_, _, stop := startAgent(t, agentDir, next)
				testutil.Eventually(t, "Brine hears the access", func() bool {
					h, _ := m.Get(id)
					return h.Connected && h.Description.GetAccess() == c.want
				})
				client, err := m.Client(id)
				if err != nil {
					t.Fatal(err)
				}
				_, err = client.ChangeContainerState(t.Context(), &agentapi.ChangeContainerStateRequest{})
				if denied := agentapi.ReasonOf(err) == agentapi.ReasonAccessDenied; denied != (c.want == readOnly) || !denied && err != nil {
					t.Errorf("a change with %v: %v", c.want, err)
				}
				stop()
			}
		})
	}
}

func TestLowerAccessIsSavedAndLogged(t *testing.T) {
	t.Parallel()
	m := openManager(t, t.TempDir())
	ts := httptest.NewServer(m)
	defer ts.Close()
	agentDir := t.TempDir()
	_, _, stop := startAgent(t, agentDir, join(t, m, ts.URL, "nas", deploy))
	testutil.Eventually(t, "the host is described", described(m, "nas"))
	stop()

	log := &testLog{t: t}
	code := join(t, m, unreachable, "nas", readOnly)
	if _, err := agentlink.OpenAgent(agentDir, code, log.logf); err != nil {
		t.Fatal(err)
	}
	// It holds on later starts too, though Brine never answered.
	ts.Close()
	for _, next := range []string{code, "", "not a code"} {
		a, err := agentlink.OpenAgent(agentDir, next, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		if a.Access() != readOnly {
			t.Errorf("access after a start with %q: %v", next, a.Access())
		}
	}
	state, err := os.ReadFile(filepath.Join(agentDir, "agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The current pairing and the new one, which waits for Brine.
	if got := strings.Count(string(state), `"access":1`); got != 2 {
		t.Errorf("saved %d read-only pairings: %s", got, state)
	}
	if !strings.Contains(log.text(), "lowers this host to read-only") {
		t.Error("the agent did not say it:", log.text())
	}
}
