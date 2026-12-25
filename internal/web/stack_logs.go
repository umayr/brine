package web

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// logPages follow and save the logs of containers. A request timeout would cut them.
type logPages struct {
	*Handler
	budget logBudget
}

func (h *logPages) routes(r router) {
	r.Get("/web/containers/{id}/logs", h.containerLogsSSE)
	r.Get("/web/hosts/{host}/containers/{id}/logs", h.hostContainerLogs)
	r.Get("/web/stacks/{name}/logs", h.stackLogs)
	r.Post("/web/stacks/{name}/logs/save", h.stackLogsSave)
}

// maxSavedLog bounds a saved file.
var maxSavedLog = 100 << 20

const saveTimeout = 10 * time.Minute

// stackLogSource is where a stack's logs are read: the host it runs on ("" for
// this one), its engine, and its containers now, running ones first.
func (h *logPages) stackLogSource(w http.ResponseWriter, name string) (host string, eng engine.Engine, find func(context.Context) ([]logTarget, error), ok bool) {
	stack, err := h.Stacks.Get(name)
	switch {
	case errors.Is(err, store.ErrStackNotFound):
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		return
	}
	switch {
	case stack.Host == "":
		eng = h.Agent.Engine()
	case stack.Host != "" && h.fleet != nil:
		eng = h.fleet.engines.Engine(stack.Host)
	default:
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	find = func(ctx context.Context) ([]logTarget, error) {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		all, err := eng.ListContainers(ctx)
		if err != nil {
			return nil, err
		}
		var out []logTarget
		for _, c := range all {
			if c.Stack == name {
				out = append(out, logTarget{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), Service: deploys.ServiceOf(c, name), State: c.State, Status: c.Status})
			}
		}
		stopped := func(t logTarget) int {
			if t.State == "running" {
				return 0
			}
			return 1
		}
		slices.SortStableFunc(out, func(a, b logTarget) int {
			return cmp.Or(stopped(a)-stopped(b), strings.Compare(a.Service, b.Service), deploys.CompareNames(a.Name, b.Name))
		})
		return out, nil
	}
	return stack.Host, eng, find, true
}

// stackLogs streams the logs of a stack's containers together, or of the one
// named by container. Services named by hide are not read.
func (h *logPages) stackLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tail, follow, marks, query, problem := logOptions(r)
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	host, eng, all, ok := h.stackLogSource(w, chi.URLParam(r, "name"))
	if !ok {
		return
	}
	only, hidden := query.Get("container"), query["hide"]
	find := func(ctx context.Context) ([]logTarget, error) {
		targets, err := all(ctx)
		return slices.DeleteFunc(targets, func(t logTarget) bool {
			return only != "" && t.Name != only || slices.Contains(hidden, t.Service)
		}), err
	}
	ctx, done, ok := h.logContext(w, r, logLimit(follow))
	if !ok {
		return
	}
	defer done()
	targets, err := find(ctx)
	if err != nil {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	// This stack has no container of that name: another stack's is not read.
	if only != "" && len(targets) == 0 {
		http.Error(w, "Container not found", http.StatusNotFound)
		return
	}
	open, timed := logOpener(eng, h.timedLogs(host, eng))
	(&logFeed{open: open, timed: timed, host: host, budget: &h.budget, find: find, follow: follow, tail: tail, marks: marks}).serve(ctx, w, targets)
}

// stackLogsSave records that logs are saved, and for a span of time sends them
// as a text file. The lines on the page are saved by the page itself.
func (h *logPages) stackLogsSave(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	host, eng, find, ok := h.stackLogSource(w, name)
	if !ok {
		return
	}
	what := r.PostFormValue("what")
	audit.NoteOption(r.Context(), what)
	switch what {
	case "shown":
		w.WriteHeader(http.StatusNoContent)
		return
	case "span":
	default:
		http.Error(w, "Choose what to save", http.StatusBadRequest)
		return
	}
	since, until, problem := logSpan(r, time.Now())
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	timed := h.timedLogs(host, eng)
	if timed == nil {
		http.Error(w, "This host runs an older version of Brine's agent, so a span of time cannot be saved. Update the agent, or save the lines shown.", http.StatusConflict)
		return
	}
	ctx, done, ok := h.logContext(w, r, saveTimeout)
	if !ok {
		return
	}
	defer done()
	targets, err := find(ctx)
	if err != nil {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	services := r.PostForm["service"]
	targets = slices.DeleteFunc(targets, func(t logTarget) bool { return len(services) > 0 && !slices.Contains(services, t.Service) })
	switch {
	case len(targets) == 0:
		http.Error(w, "There are no containers to read", http.StatusConflict)
		return
	case len(targets) > maxFollowed:
		http.Error(w, fmt.Sprintf("A file holds at most %d containers. Choose fewer services.", maxFollowed), http.StatusBadRequest)
		return
	}
	release, ok := h.budget.save(host)
	if !ok {
		http.Error(w, "Another file of logs is being saved from this host. Try again when it is done.", http.StatusTooManyRequests)
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+"-logs-"+since.UTC().Format("20060102T150405Z")+".log"))
	out := &dataSender{w: w, control: http.NewResponseController(w)}
	writeSavedLogs(ctx, out, timed, targets, since, until)
	_ = out.control.SetWriteDeadline(time.Time{}) // the connection is used again
}

func (b *logBudget) save(host string) (release func(), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.saving[host] {
		return nil, false
	}
	if b.saving == nil {
		b.saving = map[string]bool{}
	}
	b.saving[host] = true
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.saving, host)
	}, true
}

// logSpan is the span of time a form asks for: the last 15m, 1h or 24h, or
// from and to as RFC 3339.
func logSpan(r *http.Request, now time.Time) (since, until time.Time, problem string) {
	last := map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour}
	span := r.PostFormValue("span")
	if d, ok := last[span]; ok {
		return now.Add(-d), now, ""
	}
	if span != "range" {
		return since, until, "Choose a span of time"
	}
	since, err := time.Parse(time.RFC3339, r.PostFormValue("from"))
	if err != nil {
		return since, until, "Give the time the span starts"
	}
	if until, err = time.Parse(time.RFC3339, r.PostFormValue("to")); err != nil || !until.After(since) {
		return since, until, "Give a later time for the end of the span"
	}
	return since, until, ""
}

// writeSavedLogs merges the containers' logs by time into w, one line of each
// held at once. The last line says whether the file is whole.
func writeSavedLogs(ctx context.Context, w io.Writer, timed engine.TimedLogReader, targets []logTarget, since, until time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	perService := map[string]int{}
	for _, t := range targets {
		perService[t.Service]++
	}
	type source struct {
		label string
		lines chan logLine
		err   error // read after lines is closed
		head  *logLine
	}
	sources := make([]*source, len(targets))
	for i, t := range targets {
		s := &source{label: t.Service, lines: make(chan logLine)}
		if perService[t.Service] > 1 {
			s.label = t.Name
		}
		sources[i] = s
		go func() {
			defer close(s.lines)
			rc, err := timed.ReadTimedLogs(ctx, t.ID, engine.LogOptions{Since: since, Until: until})
			if err != nil {
				s.err = err
				return
			}
			defer rc.Close()
			r := bufio.NewReaderSize(rc, maxLogLine+64)
			var previous time.Time
			for {
				at, text, err := readLogLine(r, true)
				if err != nil {
					if !errors.Is(err, io.EOF) {
						s.err = err
					}
					return
				}
				// A line the engine gave no time for stays after the one before.
				if at.IsZero() {
					at = previous
				}
				previous = at
				select {
				case s.lines <- logLine{at: at, text: text}:
				case <-ctx.Done():
					s.err = ctx.Err()
					return
				}
			}
		}()
	}

	out := bufio.NewWriter(w)
	written, count := 0, 0
	var unread []string
	next := func(s *source) {
		s.head = nil
		if l, ok := <-s.lines; ok {
			s.head = &l
		} else if s.err != nil {
			unread = append(unread, s.label)
		}
	}
	for _, s := range sources {
		next(s)
	}
	// Room for the last line is kept under the limit.
	const room = 4 << 10
	full := false
	for ctx.Err() == nil {
		var first *source
		for _, s := range sources {
			if s.head != nil && (first == nil || s.head.at.Before(first.head.at)) {
				first = s
			}
		}
		if first == nil {
			break
		}
		at := "-"
		if !first.head.at.IsZero() {
			at = first.head.at.Format(time.RFC3339Nano)
		}
		line := at + " " + first.label + " | " + first.head.text + "\n"
		if written+len(line) > maxSavedLog-room {
			full = true
			break
		}
		n, err := out.WriteString(line)
		if err != nil {
			return
		}
		written, count = written+n, count+1
		next(first)
	}
	switch {
	case full:
		fmt.Fprintf(out, "# NOT WHOLE: stopped at the %d MB limit after %d lines.\n", maxSavedLog>>20, count)
	case ctx.Err() != nil:
		fmt.Fprintf(out, "# NOT WHOLE: reading was stopped after %d lines.\n", count)
	case len(unread) > 0:
		fmt.Fprintf(out, "# NOT WHOLE: %s could not be read to the end. %d lines.\n", strings.Join(unread, ", "), count)
	default:
		fmt.Fprintf(out, "# End of logs: %d lines.\n", count)
	}
	_ = out.Flush()
}

// containerLogsSSE streams container logs as Server-Sent Events.
func (h *logPages) containerLogsSSE(w http.ResponseWriter, r *http.Request) {
	h.streamContainerLogs(w, r, "", func() engine.Engine { return h.Agent.Engine() }, chi.URLParam(r, "id"))
}

func (h *logPages) hostContainerLogs(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.containers.remoteHost(w, r, "host")
	if !ok {
		return
	}
	if !host.Connected {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	h.streamContainerLogs(w, r, host.ID, func() engine.Engine { return h.fleet.engines.Engine(host.ID) }, chi.URLParam(r, "id"))
}

// streamContainerLogs streams one container's logs from an engine, this host's
// (host "") or a paired host's.
func (h *logPages) streamContainerLogs(w http.ResponseWriter, r *http.Request, host string, eng func() engine.Engine, id string) {
	tail, follow, marks, _, problem := logOptions(r)
	if problem != "" {
		http.Error(w, problem, http.StatusBadRequest)
		return
	}
	ctx, done, ok := h.logContext(w, r, logLimit(follow))
	if !ok {
		return
	}
	defer done()
	e := eng()
	open, timed := logOpener(e, h.timedLogs(host, e))
	// Opened here, so that a container that cannot be read is an error answer.
	feed := &logFeed{timed: timed, host: host, budget: &logBudget{}, follow: follow, tail: tail, marks: marks}
	options := engine.LogOptions{Follow: follow, Tail: tail}
	if mark, ok := feed.lost(""); ok {
		options = mark.goOn(follow)
	}
	rc, err := open(ctx, id, options)
	if err != nil {
		http.Error(w, "Container logs unavailable", http.StatusBadGateway)
		return
	}
	feed.open = func(context.Context, string, engine.LogOptions) (io.ReadCloser, error) { return rc, nil }
	feed.serve(ctx, w, []logTarget{{ID: id}})
}

type openLog func(ctx context.Context, id string, o engine.LogOptions) (io.ReadCloser, error)

// logOpener reads e's logs, with times where reader can give them.
func logOpener(e engine.Engine, reader engine.TimedLogReader) (open openLog, timed bool) {
	if reader != nil {
		return reader.ReadTimedLogs, true
	}
	return func(ctx context.Context, id string, o engine.LogOptions) (io.ReadCloser, error) {
		return e.ContainerLogs(ctx, id, o.Follow, o.Tail)
	}, false
}

// timedLogs is how to read a log with times on the engine of host, or nil where
// there is none: an older agent ignores what is asked of it.
func (h *logPages) timedLogs(host string, e engine.Engine) engine.TimedLogReader {
	if host != "" {
		if h.fleet == nil {
			return nil
		}
		if of, ok := h.fleet.dir.Get(host); !ok || !hasFeature(of.Description, agentapi.Feature_FEATURE_LOG_TIMES) {
			return nil
		}
	}
	reader, _ := engine.As[engine.TimedLogReader](e)
	return reader
}

// logOptions reads tail, 1 to 1000 (a paired host's agent refuses "all of
// it"), and follow.
//
// marks is where the page's lost stream had got to.
func logOptions(r *http.Request) (tail int, follow bool, marks map[string]logMark, query url.Values, problem string) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return 0, false, nil, nil, "invalid log options"
	}
	if marks, err = logMarks(query); err != nil {
		return 0, false, nil, nil, err.Error()
	}
	tail, follow = 100, true
	if values, present := query["tail"]; present {
		n, err := 0, error(nil)
		if len(values) == 1 {
			n, err = strconv.Atoi(values[0])
		}
		if err != nil || n < 1 || n > 1000 {
			return 0, false, nil, nil, "tail must be between 1 and 1000"
		}
		tail = n
	}
	if values, present := query["follow"]; present {
		if len(values) != 1 || (values[0] != "0" && values[0] != "1") {
			return 0, false, nil, nil, "follow must be 0 or 1"
		}
		follow = values[0] == "1"
	}
	return tail, follow, marks, query, ""
}

// logContext ends a read of logs after limit, and when the session that asked
// for it ends.
func (h *logPages) logContext(w http.ResponseWriter, r *http.Request, limit time.Duration) (context.Context, func(), bool) {
	ctx, release := r.Context(), func() {}
	if auth.CookieAuthenticated(r) {
		live, done, ok := h.Auth.SessionContext(r)
		if !ok {
			http.Error(w, "Log session unavailable", http.StatusForbidden)
			return nil, nil, false
		}
		ctx, release = live, done
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	return ctx, func() { cancel(); release() }, true
}

func logLimit(follow bool) time.Duration {
	if follow {
		return 5 * time.Minute
	}
	return 15 * time.Second
}
