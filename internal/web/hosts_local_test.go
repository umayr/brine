package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/testutil"
)

// thisMachineRow renders the Hosts list without sign-in and returns this
// machine's row and the whole page.
func thisMachineRow(t *testing.T, h *Handler) (string, string) {
	t.Helper()
	authn := testutil.Auth(t, auth.Config{NoAuth: true})
	h.Auth = authn
	w := httptest.NewRecorder()
	h.hosts.hostsList(w, httptest.NewRequest(http.MethodGet, "/hosts", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	return regexp.MustCompile(`(?s)<li class="ui-lines-row[^>]*data-host="local".*?</li>`).FindString(body), body
}

func localEngineHandler(t *testing.T, eng containerListEngine) *Handler {
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/docker.sock"
	return newHandler(t, Deps{Agent: agent.NewLocalAgent(eng, runner), Engine: "docker"})
}

// Without Brine's own agent the row is what one container listing observed.
func TestThisMachineRow(t *testing.T) {
	t.Parallel()
	row, body := thisMachineRow(t, localEngineHandler(t, containerListEngine{}))
	for _, want := range []string{`data-href="/containers"`, ">this host<", "Docker", "unix:///synthetic/docker.sock", "ui-mark-ok", `aria-label="Connected"`, `href="/containers"`, "stacks on Brine&#39;s own host cannot deploy"} {
		if !strings.Contains(row, want) {
			t.Errorf("row lacks %q: %s", want, row)
		}
	}
	for _, unwanted := range []string{"/hosts/local", "Not seen since Brine started", "/targets"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("page shows %q", unwanted)
		}
	}
}

func TestThisMachineIsNeverAssumedReachable(t *testing.T) {
	t.Parallel()
	row, _ := thisMachineRow(t, localEngineHandler(t, containerListEngine{err: errors.New("private engine detail")}))
	if !strings.Contains(row, "ui-mark-wrong") || !strings.Contains(row, ">engine unavailable<") || strings.Contains(row, "Connected") || strings.Contains(row, "private engine detail") {
		t.Fatalf("unavailable engine: %s", row)
	}
}
