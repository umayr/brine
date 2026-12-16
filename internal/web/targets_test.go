package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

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
	runner := dill.New("dill")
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
		"Remote targets are not enabled on this Brine.",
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

func TestTargetsRemoteMixedStates(t *testing.T) {
	h := targetsHandler(containerListEngine{})
	h.EnableRemoteTargets(func(context.Context) ([]RemoteTarget, error) {
		return []RemoteTarget{
			{ID: "up", Name: "up", State: "reachable"},
			{ID: "down", Name: "down", State: "unreachable"},
			{ID: "old & gone", Name: "old & gone", State: "revoked"},
			{ID: "plain", Name: "plain", State: "enrolled"},
			{ID: "old-ssh", Name: "old-ssh", State: "SSH, unsupported", Legacy: true},
		}, nil
	})
	body := targetsBody(t, h)
	for id, tone := range map[string]string{"up": "ok", "down": "err", "old&#43;%26&#43;gone": "warn", "plain": "info"} {
		row := rowOf(body, "/remote/inventory?host="+id)
		if !strings.Contains(row, "ui-badge-"+tone) {
			t.Errorf("%s: want tone %s in %s", id, tone, row)
		}
	}
	plain := rowOf(body, "host=plain")
	for _, want := range []string{"Read and deploy", `href="/remote/deployment?host=plain"`, "Live availability is checked when inventory is opened.", "enrolled"} {
		if !strings.Contains(plain, want) {
			t.Errorf("plain row missing %q: %s", want, plain)
		}
	}
	legacy := ""
	for _, chunk := range strings.Split(body, "<tr") {
		if strings.Contains(chunk, "old-ssh") {
			legacy = chunk
		}
	}
	for _, want := range []string{"ui-badge-warn", "Not supported", "SSH target", "left unchanged"} {
		if !strings.Contains(legacy, want) {
			t.Errorf("legacy row missing %q: %s", want, legacy)
		}
	}
	for _, banned := range []string{"/remote/inventory", "/remote/deployment", "data-href"} {
		if strings.Contains(legacy, banned) {
			t.Errorf("legacy SSH row offers %q: %s", banned, legacy)
		}
	}
	if strings.Contains(body, "/remote/enrollment") || strings.Contains(body, "Enroll target") {
		t.Error("enrollment link still offered")
	}
	for _, want := range []string{`href="/remote"`, "Pair target", "Remote hosts are not contacted here"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body, "Last seen") {
		t.Error("Last seen shown although no host reports one")
	}
	if got := strings.Count(body, `data-row`); got != 6 {
		t.Errorf("%d rows, want local + 5 remote", got)
	}
	if strings.Index(body, `id="target-local"`) > strings.Index(body, "host=up") {
		t.Error("local target is not first")
	}
}

func TestTargetsUnknownStateStaysUnknown(t *testing.T) {
	h := targetsHandler(containerListEngine{})
	seen := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	h.EnableRemoteTargets(func(context.Context) ([]RemoteTarget, error) {
		return []RemoteTarget{{ID: "odd", Name: "odd", State: "<b>weird</b>"}, {ID: "blank", Name: "blank"}, {ID: "seen", Name: "seen", State: "reachable", LastSeen: seen}}, nil
	})
	body := targetsBody(t, h)
	odd := rowOf(body, "host=odd")
	if !strings.Contains(odd, "ui-badge-unknown") || !strings.Contains(odd, "&lt;b&gt;weird&lt;/b&gt;") || strings.Contains(odd, "<b>weird") || !strings.Contains(odd, "Not confirmed by the registry.") {
		t.Errorf("unknown state: %s", odd)
	}
	if blank := rowOf(body, "host=blank"); !strings.Contains(blank, "ui-badge-unknown") || !strings.Contains(blank, "Not reported") {
		t.Errorf("blank state: %s", blank)
	}
	// A reported last-seen adds the column; hosts without one say so.
	if !strings.Contains(body, "<th>Last seen</th>") || !strings.Contains(rowOf(body, "host=seen"), `datetime="2025-01-02T03:04:05Z"`) || !strings.Contains(rowOf(body, "host=odd"), "Not reported") {
		t.Error("last seen column")
	}
}

func TestTargetsRemoteListFailureIsNotEmpty(t *testing.T) {
	h := targetsHandler(containerListEngine{})
	h.EnableRemoteTargets(func(context.Context) ([]RemoteTarget, error) { return nil, errors.New("private registry detail") })
	body := targetsBody(t, h)
	if !strings.Contains(body, "Remote hosts unavailable") || !strings.Contains(body, "remote hosts are unknown") || strings.Contains(body, "No remote hosts paired") || strings.Contains(body, "private registry detail") {
		t.Fatal("registry failure must read as unknown, not empty")
	}
	h.EnableRemoteTargets(func(context.Context) ([]RemoteTarget, error) { return nil, nil })
	body = targetsBody(t, h)
	if !strings.Contains(body, "No remote hosts paired") || strings.Contains(body, "Remote hosts unavailable") {
		t.Fatal("empty registry")
	}
}

func TestRenderShellWrapsBodyAndKeepsStatus(t *testing.T) {
	h := &Handler{}
	h.EnableRemoteNavigation()
	w := httptest.NewRecorder()
	h.RenderShell(w, httptest.NewRequest(http.MethodGet, "/remote", nil), http.StatusConflict, "Remote hosts", `<p id="body-marker">hello</p>`)
	body := w.Body.String()
	if w.Code != http.StatusConflict || !strings.Contains(body, `<main id="main-content"`) || !strings.Contains(body, `<p id="body-marker">hello</p>`) || !strings.Contains(body, "<title>Remote hosts — Brine</title>") {
		t.Fatalf("status %d body %s", w.Code, body)
	}
	if !strings.Contains(body, `href="/targets" title="Targets (g t)" aria-current="page"`) {
		t.Error("remote pages do not mark Targets current")
	}
}
