package web

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
)

func TestContainerLogsRejectsInvalidTail(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"tail=", "tail=abc", "tail=0", "tail=-1", "tail=1001", "tail=1&tail=2", "tail=%ZZ", "follow=", "follow=yes", "follow=0&follow=1"} {
		t.Run(query, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("GET", "/logs?"+query, nil)
			(newHandler(t, Deps{})).logs.containerLogsSSE(w, r)
			if w.Code != 400 {
				t.Fatalf("status = %d, want 400", w.Code)
			}
		})
	}
}

type localLogFixture struct {
	engine.Engine
	follow    bool
	tail      int
	remaining time.Duration
	failure   bool
}

func (e *localLogFixture) ReadTimedLogs(ctx context.Context, _ string, o engine.LogOptions) (io.ReadCloser, error) {
	e.follow, e.tail = o.Follow, o.Tail
	if deadline, ok := ctx.Deadline(); ok {
		e.remaining = time.Until(deadline)
	}
	if e.failure {
		return nil, errors.New("synthetic private daemon detail")
	}
	return io.NopCloser(strings.NewReader("fixture <log>\n")), nil
}

func TestContainerLogsSnapshotAndFollow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		query  string
		follow bool
		tail   int
		bound  time.Duration
	}{
		{"", true, 100, 5 * time.Minute},
		{"?tail=1000&follow=0", false, 1000, 15 * time.Second},
	} {
		e := &localLogFixture{}
		h := newHandler(t, Deps{Agent: agent.NewLocalAgent(e, nil)})
		w := httptest.NewRecorder()
		h.logs.containerLogsSSE(w, httptest.NewRequest("GET", "/logs"+tc.query, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || e.follow != tc.follow || e.tail != tc.tail ||
			e.remaining <= 0 || e.remaining > tc.bound || !strings.Contains(w.Body.String(), `fixture \u003clog\u003e`) || !strings.Contains(w.Body.String(), "event: done") {
			t.Fatalf("unexpected logs: response=%d follow=%v tail=%d time remaining=%v", w.Code, e.follow, e.tail, e.remaining)
		}
	}
	e := &localLogFixture{failure: true}
	h := newHandler(t, Deps{Agent: agent.NewLocalAgent(e, nil)})
	w := httptest.NewRecorder()
	h.logs.containerLogsSSE(w, httptest.NewRequest("GET", "/logs", nil))
	if w.Code != 502 || w.Body.String() != "Container logs unavailable\n" {
		t.Fatal("log-open error was not sanitized")
	}
}

// linesLog answers with the reader set.
type linesLog struct {
	engine.Engine
	reader io.Reader
}

func (e linesLog) ReadTimedLogs(context.Context, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(e.reader), nil
}

type failingLogReader struct{}

func (failingLogReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestStreamContainerLogs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		reader         io.Reader
		want, unwanted string
	}{
		{"completed", strings.NewReader("<hello> & world\n"), `"\u003chello\u003e \u0026 world"`, "event: stream-error"},
		{"failed", failingLogReader{}, "event: stream-error", "event: done"},
		{"output then failure", io.MultiReader(strings.NewReader("first line\n"), failingLogReader{}), "first line", "event: done"},
		{"oversized line", strings.NewReader(strings.Repeat("x", 1024*1024+1)), "line cut at", "event: stream-error"},
		{"empty", strings.NewReader(""), "event: done", "event: stream-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h := newHandler(t, Deps{Agent: agent.NewLocalAgent(linesLog{reader: tc.reader}, nil)})
			h.logs.containerLogsSSE(w, httptest.NewRequest("GET", "/logs", nil))
			if body := w.Body.String(); !strings.Contains(body, tc.want) || strings.Contains(body, tc.unwanted) {
				t.Fatalf("unexpected stream: %.400q", body)
			}
		})
	}
}
