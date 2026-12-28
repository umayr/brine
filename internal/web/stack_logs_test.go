package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
)

// stackLogEngine answers with the lines set for each container, at once, and
// ends; a container without any cannot be read.
type stackLogEngine struct {
	engine.Engine
	mu         sync.Mutex
	containers []engine.ContainerInfo
	logs       map[string]string
	asked      []engine.LogOptions
}

func (e *stackLogEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.containers, nil
}

func (e *stackLogEngine) ReadTimedLogs(_ context.Context, id string, o engine.LogOptions) (io.ReadCloser, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked = append(e.asked, o)
	text, ok := e.logs[id]
	if !ok {
		return nil, errors.New("synthetic private daemon detail")
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func logRig(t *testing.T, eng *stackLogEngine) http.Handler {
	t.Helper()
	stacks := testutil.Stacks(t, "")
	testutil.Create(t, stacks, "web", "x = 1\n")
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(eng, nil), Stacks: stacks})
	r := chi.NewRouter()
	r.Get("/web/stacks/{host}/{name}/logs", h.logs.stackLogs)
	r.Post("/web/stacks/{host}/{name}/logs/save", h.logs.stackLogsSave)
	return r
}

func logContainer(stack, name, service string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: name + "-id", Name: name, Stack: stack, State: "running", Labels: map[string]string{"dill.service": service}}
}

func twoServices() *stackLogEngine {
	return &stackLogEngine{
		containers: []engine.ContainerInfo{logContainer("web", "web-app", "app"), logContainer("web", "web-db", "db"), logContainer("web", "web-broken", "broken"), logContainer("other", "other-app", "app")},
		logs: map[string]string{
			"web-app-id":   "2026-01-02T00:00:01Z app one\n2026-01-02T00:00:03Z app two\n",
			"web-db-id":    "2026-01-02T00:00:02Z db one\n",
			"other-app-id": "2026-01-02T00:00:00Z another stack\n",
		},
	}
}

func TestStackLogsMergeByTime(t *testing.T) {
	t.Parallel()
	eng := twoServices()
	h := logRig(t, eng)
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/web/stacks/local/web/logs"+query, nil))
		return w
	}
	body := get("?follow=0&tail=100").Body.String()
	one, two, three := strings.Index(body, "app one"), strings.Index(body, "db one"), strings.Index(body, "app two")
	if one < 0 || two < one || three < two || !strings.Contains(body, "event: done") || !strings.Contains(body, "Cannot be read now.") {
		t.Fatalf("merged: %s", body)
	}
	if strings.Contains(body, "another stack") || strings.Contains(body, "synthetic private") || strings.Contains(body, "other-app") {
		t.Fatalf("not this stack's, or not to be said: %s", body)
	}
	// The lines at first are shared between the containers.
	if eng.asked[0].Tail != 34 {
		t.Errorf("tail: %+v", eng.asked[0])
	}
	if body := get("?follow=0&hide=db").Body.String(); strings.Contains(body, "db one") || !strings.Contains(body, "app one") {
		t.Fatalf("hidden: %s", body)
	}
	if body := get("?follow=0&container=web-db").Body.String(); !strings.Contains(body, "db one") || strings.Contains(body, "app one") {
		t.Fatalf("one container: %s", body)
	}
	for query, code := range map[string]int{"?container=other-app": http.StatusNotFound, "?tail=0": http.StatusBadRequest} {
		if w := get(query); w.Code != code {
			t.Errorf("%s: %d", query, w.Code)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/web/stacks/local/missing/logs", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("missing stack: %d", w.Code)
	}
}

// A page that lost its stream goes on from what it has: no line twice, none left
// out, also of those written at the same moment.
func TestStackLogsGoOnAfterALostStream(t *testing.T) {
	t.Parallel()
	eng := &stackLogEngine{
		containers: []engine.ContainerInfo{logContainer("web", "web-app", "app"), logContainer("web", "web-db", "db")},
		logs: map[string]string{
			"web-app-id": "2026-01-02T00:00:01Z app one\n2026-01-02T00:00:01Z app same moment\n2026-01-02T00:00:03Z app two\n",
			"web-db-id":  "2026-01-02T00:00:00Z db before\n2026-01-02T00:00:02Z db while away\n",
		},
	}
	h := logRig(t, eng)
	get := func(after string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/web/stacks/local/web/logs?follow=0&after="+url.QueryEscape(after), nil))
		return w
	}
	body := get("2026-01-02T00:00:01Z~1~web-app").Body.String()
	for _, want := range []string{"app same moment", "app two", "db while away"} {
		if strings.Count(body, want) != 1 {
			t.Errorf("%q is missing: %s", want, body)
		}
	}
	for _, unwanted := range []string{"app one", "db before"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("%q was sent again: %s", unwanted, body)
		}
	}
	since := time.Date(2026, 1, 2, 0, 0, 1, 0, time.UTC).Add(-1)
	if o := eng.asked[0]; !o.Since.Equal(since) || o.Tail != maxQueuedLines {
		t.Errorf("asked: %+v", o)
	}
	for _, bad := range []string{"yesterday~1~web-app", "2026-01-02T00:00:01Z", "2026-01-02T00:00:01Z~-1~web-app"} {
		if w := get(bad); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", bad, w.Code)
		}
	}

	// The one container of its own page has no name in the address.
	page := newHandler(t, Deps{Agent: agent.NewLocalAgent(eng, nil)})
	r := chi.NewRouter()
	r.Get("/web/containers/{id}/logs", page.logs.containerLogsSSE)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/web/containers/web-app-id/logs?after="+url.QueryEscape("2026-01-02T00:00:01Z~2~"), nil))
	if body := w.Body.String(); strings.Contains(body, "app one") || strings.Contains(body, "same moment") || !strings.Contains(body, "app two") {
		t.Errorf("one container: %s", body)
	}
}

// A follow goes on past the end of a container's stream: it is read again from
// where it got to, and a new one joins. Past 30 the rest are named.
func TestStackLogsFollowJoinsAndIsBounded(t *testing.T) {
	eng := &stackLogEngine{logs: map[string]string{}}
	for i := range maxFollowed + 2 {
		name := fmt.Sprintf("web-%02d", i)
		eng.containers = append(eng.containers, logContainer("web", name, name))
		eng.logs[name+"-id"] = "2026-01-02T00:00:01Z from " + name + "\n"
	}
	h := logRig(t, eng)
	ctx, cancel := context.WithTimeout(t.Context(), logScanEvery+2*time.Second)
	defer cancel()
	was := logQuiet
	logQuiet = time.Second
	defer func() { logQuiet = was }()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/web/stacks/local/web/logs", nil))
	body := w.Body.String()
	if !strings.Contains(body, `"label":"web-30","name":"web-30","service":"web-30","unfollowed":true`) {
		t.Fatalf("the rest are not named: %s", body)
	}
	if !strings.Contains(body, "\n\n:\n\n") {
		t.Error("a quiet stream sends nothing")
	}
	if got := strings.Count(body, "from web-00"); got != 1 {
		t.Errorf("a line was sent %d times", got)
	}
	again := false
	for _, o := range eng.asked {
		again = again || !o.Since.IsZero()
	}
	if !again {
		t.Error("a running container whose stream ended was not read again")
	}
}

func TestSavedStackLogs(t *testing.T) {
	eng := twoServices()
	h := logRig(t, eng)
	save := func(stack string, form url.Values) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/web/stacks/local/"+stack+"/logs/save", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		h.ServeHTTP(w, r)
		return w
	}
	span := url.Values{"what": {"span"}, "span": {"range"}, "from": {"2026-01-02T00:00:00Z"}, "to": {"2026-01-03T00:00:00Z"}, "service": {"app", "db"}}
	w := save("web", span)
	want := "2026-01-02T00:00:01Z app | app one\n2026-01-02T00:00:02Z db | db one\n2026-01-02T00:00:03Z app | app two\n# End of logs: 3 lines.\n"
	if w.Code != 200 || w.Body.String() != want || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment; filename=\"web-logs-") {
		t.Fatalf("file: %d %v %s", w.Code, w.Header(), w.Body)
	}
	all := url.Values{"what": {"span"}, "span": {"1h"}}
	if body := save("web", all).Body.String(); !strings.HasSuffix(body, "# NOT WHOLE: broken could not be read to the end. 3 lines.\n") || strings.Contains(body, "synthetic private") {
		t.Fatalf("a container that cannot be read: %s", body)
	}
	defer func(was int) { maxSavedLog = was }(maxSavedLog)
	maxSavedLog = 4<<10 + 50
	if body := save("web", span).Body.String(); !strings.Contains(body, "app one") || strings.Contains(body, "app two") || !strings.Contains(body, "# NOT WHOLE: stopped at the") {
		t.Fatalf("at the limit: %s", body)
	}
	if w := save("web", url.Values{"what": {"shown"}}); w.Code != http.StatusNoContent {
		t.Errorf("shown: %d", w.Code)
	}
	if w := save("missing", span); w.Code != http.StatusNotFound {
		t.Errorf("missing stack: %d", w.Code)
	}
	for name, form := range map[string]url.Values{
		"nothing":  {},
		"no span":  {"what": {"span"}},
		"backward": {"what": {"span"}, "span": {"range"}, "from": {"2026-01-03T00:00:00Z"}, "to": {"2026-01-02T00:00:00Z"}},
	} {
		if w := save("web", form); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
}

// More than can wait for the browser is dropped, oldest first, and said.
func TestStackLogsSayWhatWasSkipped(t *testing.T) {
	t.Parallel()
	var text strings.Builder
	for i := range maxQueuedLines + 100 {
		fmt.Fprintf(&text, "2026-01-02T00:00:01Z line %d\n", i)
	}
	eng := &stackLogEngine{containers: []engine.ContainerInfo{logContainer("web", "web-app", "app")}, logs: map[string]string{"web-app-id": text.String()}}
	w := httptest.NewRecorder()
	logRig(t, eng).ServeHTTP(w, httptest.NewRequest("GET", "/web/stacks/local/web/logs?follow=0", nil))
	if body := w.Body.String(); !strings.Contains(body, `"skipped":100`) || strings.Contains(body, `"line 99"`) || !strings.Contains(body, `"line 100"`) {
		t.Fatalf("skipped: %.300s", body)
	}
}
