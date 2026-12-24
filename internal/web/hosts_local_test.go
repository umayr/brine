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
)

// thisMachineRow renders the Hosts list without sign-in and returns this
// machine's row and the whole page.
func thisMachineRow(t *testing.T, h *Handler) (string, string) {
	t.Helper()
	authn, err := auth.New(auth.Config{NoAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	h.auth = authn
	w := httptest.NewRecorder()
	h.hostsList(w, httptest.NewRequest(http.MethodGet, "/hosts", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	return regexp.MustCompile(`(?s)<div class="ui-host" [^>]*data-host="local".*?\n  </div>`).FindString(body), body
}

func localEngineHandler(eng containerListEngine) *Handler {
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/docker.sock"
	return &Handler{agent: agent.NewLocalAgent(eng, runner), engine: "docker"}
}

// Without Brine's own agent the row is what one container listing observed.
func TestThisMachineRow(t *testing.T) {
	row, body := thisMachineRow(t, localEngineHandler(containerListEngine{}))
	for _, want := range []string{`data-href="/containers"`, ">this host<", "Docker", "unix:///synthetic/docker.sock", "ui-mark-ok", "Reachable", `href="/containers"`, "stacks on Brine&#39;s own host cannot deploy"} {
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
	row, _ := thisMachineRow(t, localEngineHandler(containerListEngine{err: errors.New("private engine detail")}))
	if !strings.Contains(row, "ui-mark-wrong") || !strings.Contains(row, "Unavailable") || strings.Contains(row, "Reachable") || strings.Contains(row, "private engine detail") {
		t.Fatalf("unavailable engine: %s", row)
	}
	row, _ = thisMachineRow(t, &Handler{})
	if !strings.Contains(row, "ui-mark-unknown") || !strings.Contains(row, "Unknown") || strings.Contains(row, "Reachable") {
		t.Fatalf("no engine: %s", row)
	}
}
