package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
)

func targetsBody(t *testing.T, h *Handler) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.targetsPage(w, httptest.NewRequest(http.MethodGet, "/targets", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func targetsHandler(eng containerListEngine) *Handler {
	runner := dill.New()
	runner.Engine = "docker"
	runner.Socket = "/synthetic/docker.sock"
	return &Handler{agent: agent.NewLocalAgent(eng, runner), engine: "docker"}
}

func rowOf(body, id string) string {
	m := regexp.MustCompile(`(?s)<tr[^>]*` + regexp.QuoteMeta(id) + `.*?</tr>`).FindString(body)
	return m
}

func TestTargetsLocalOnly(t *testing.T) {
	body := targetsBody(t, targetsHandler(containerListEngine{}))
	for _, want := range []string{
		`aria-current="page"`, `id="target-local"`, `data-href="/containers"`, "Local", "docker", "unix:///synthetic/docker.sock",
		"ui-badge-ok", "Reachable", "Configured only; target negotiation and readiness not established",
		"Other machines are paired with Brine",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unwanted := range []string{"Enroll target", "/remote/", "No remote hosts paired", "Last seen"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("local-only page shows %q", unwanted)
		}
	}
	if !strings.Contains(body, `href="/targets" title="Targets (g t)" aria-current="page"`) {
		t.Error("nav does not mark Targets current")
	}
}

func TestTargetsLocalUnavailableIsNotReachable(t *testing.T) {
	body := targetsBody(t, targetsHandler(containerListEngine{err: errors.New("private engine detail")}))
	if !strings.Contains(body, "ui-badge-err") || !strings.Contains(body, "Unavailable") || strings.Contains(body, "Reachable") || strings.Contains(body, "private engine detail") {
		t.Fatalf("unavailable engine: %s", rowOf(body, "target-local"))
	}
	// No engine configured at all: unknown, never reachable.
	body = targetsBody(t, &Handler{})
	if !strings.Contains(body, "ui-badge-unknown") || !strings.Contains(body, "Unknown") || strings.Contains(body, "Reachable") {
		t.Fatalf("no engine: %s", rowOf(body, "target-local"))
	}
}
