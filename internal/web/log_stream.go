package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
)

const (
	// maxFollowed is how many containers Brine follows at once on one host, for
	// all open pages together.
	maxFollowed = 30
	// logHold is how long a line waits for an earlier one from another container.
	logHold = 300 * time.Millisecond
	// logFirstWait bounds the wait for the lines written before the page opened.
	logFirstWait = 3 * time.Second
	logScanEvery = 5 * time.Second
)

// logQuiet is how long a stream is silent before a comment is sent, so that a
// proxy does not take a quiet log for a dead connection.
var logQuiet = 20 * time.Second

// logMark is how far a log was read: the time of its newest line, and how many
// lines of that time were read.
type logMark struct {
	at    time.Time
	lines int
}

// logMarks is what a page that lost its stream has of each container, by name:
// "after" in its address, as time~lines~name.
func logMarks(query url.Values) (map[string]logMark, error) {
	marks := map[string]logMark{}
	for _, value := range query["after"] {
		at, rest, _ := strings.Cut(value, "~")
		count, name, ok := strings.Cut(rest, "~")
		t, err := time.Parse(time.RFC3339Nano, at)
		n, cerr := strconv.Atoi(count)
		if !ok || err != nil || cerr != nil || n < 0 {
			return nil, errors.New("invalid log position")
		}
		marks[name] = logMark{t.UTC(), n}
	}
	return marks, nil
}

// goOn asks for what was written from the mark on. What does not fit the page is
// not asked for. Podman leaves out the time itself, so one just before is given.
func (m logMark) goOn(follow bool) engine.LogOptions {
	return engine.LogOptions{Follow: follow, Since: m.at.Add(-1), Tail: maxQueuedLines}
}

// logBudget counts the containers followed on each host.
type logBudget struct {
	mu     sync.Mutex
	n      map[string]int
	saving map[string]bool
}

func (b *logBudget) follow(host string) (release func(), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n[host] >= maxFollowed {
		return nil, false
	}
	if b.n == nil {
		b.n = map[string]int{}
	}
	b.n[host]++
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.n[host]--
	}, true
}

// logTarget is a container whose log is read.
type logTarget struct {
	ID, Name, Service string
	State, Status     string
}

type logSource struct {
	logTarget
	label                    string
	active, gone, unfollowed bool
	// What the last read of it got to, for one that goes on from there.
	read        bool
	last        logMark
	lastText    string
	endedStatus string
	failures    int
	retryAt     time.Time
}

type logEnd struct {
	src      int
	last     logMark
	lastText string
	err      error
}

// logFeed is one browser's stream of one or more containers' logs.
type logFeed struct {
	open openLog
	// timed is set when open puts the engine's time before every line.
	timed  bool
	host   string
	budget *logBudget
	// find lists the containers again, for those that start, restart or are
	// replaced. It is nil for the one container of a container's page.
	find   func(context.Context) ([]logTarget, error)
	follow bool
	tail   int
	// marks is where the page got to before it lost its stream, if it did.
	marks map[string]logMark

	started time.Time
	each    int
	queue   logQueue
	sources []*logSource
	ended   chan logEnd
	opened  chan struct{}
	running int
}

// attach reads one source, if it may be read now.
func (f *logFeed) attach(ctx context.Context, i int, first bool) {
	s := f.sources[i]
	release := func() {}
	if f.follow {
		var ok bool
		if release, ok = f.budget.follow(f.host); !ok {
			s.unfollowed = true
			return
		}
	}
	s.active, s.unfollowed = true, false
	o := engine.LogOptions{Follow: f.follow, Tail: f.each}
	var after logMark
	repeated := ""
	switch {
	case s.read && f.timed && !s.last.at.IsZero():
		after = s.last
		o = after.goOn(f.follow)
	case s.read:
		// Without times only the last line can be asked for again.
		o.Tail, repeated = 1, s.lastText
	case !first && f.timed:
		o.Since, o.Tail = f.started, maxQueuedLines
	}
	f.running++
	go func() {
		defer release()
		end := logEnd{src: i, last: after, lastText: repeated}
		rc, err := f.open(ctx, s.ID, o)
		f.opened <- struct{}{}
		if err == nil {
			// Closed also when the stream ends, to stop a read that waits.
			closeOnce := sync.OnceFunc(func() { _ = rc.Close() })
			stop := context.AfterFunc(ctx, closeOnce)
			end.last, end.lastText, end.err = f.enqueue(rc, i, after, repeated)
			stop()
			closeOnce()
		} else {
			end.err = err
		}
		f.ended <- end
	}()
}

// enqueue puts the lines of one read into the queue. Lines up to the mark after,
// or a first line that is repeated, were sent by an earlier read.
func (f *logFeed) enqueue(rc io.Reader, src int, after logMark, repeated string) (last logMark, lastText string, err error) {
	r := bufio.NewReaderSize(rc, maxLogLine+64)
	last, lastText = after, repeated
	sent := after.lines
	for first := true; ; first = false {
		at, text, err := readLogLine(r, f.timed)
		if errors.Is(err, io.EOF) {
			return last, lastText, nil
		}
		if err != nil {
			return last, lastText, err
		}
		if !at.IsZero() && at.Before(after.at) || first && repeated != "" && text == repeated {
			continue
		}
		if at.Equal(after.at) && sent > 0 {
			sent--
			continue
		}
		switch {
		case at.After(last.at):
			last = logMark{at, 1}
		case at.Equal(last.at):
			last.lines++
		}
		lastText = text
		f.queue.push(logLine{src: src, at: at, text: text, timed: !at.IsZero()}, f.started)
	}
}

// update takes a new list of the containers: it joins new ones, and those that
// run again, and marks those that are gone.
func (f *logFeed) update(ctx context.Context, targets []logTarget, first bool) {
	perService := map[string]int{}
	for _, t := range targets {
		perService[t.Service]++
	}
	present := map[string]bool{}
	var join []int
	for _, t := range targets {
		present[t.ID] = true
		i := 0
		for ; i < len(f.sources) && f.sources[i].ID != t.ID; i++ {
		}
		if i == len(f.sources) {
			s := &logSource{}
			if first {
				s.last, s.read = f.lost(t.Name)
			}
			f.sources = append(f.sources, s)
		}
		s := f.sources[i]
		s.logTarget, s.gone, s.label = t, false, t.Service
		if perService[t.Service] > 1 {
			s.label = t.Name
		}
		switch {
		case s.active:
		case s.failures > 0:
			if time.Now().After(s.retryAt) {
				join = append(join, i)
			}
		case first, !s.read:
			join = append(join, i)
		case f.follow && (t.State == "running" || t.Status != s.endedStatus):
			join = append(join, i)
		}
	}
	for _, s := range f.sources {
		s.gone = !present[s.ID]
	}
	if first {
		f.each = f.tail
		if n := len(join); n > 1 {
			f.each = max((f.tail+n-1)/n, 5)
		}
	}
	for n, i := range join {
		// A snapshot holds no place in the budget, and is bounded here.
		if !f.follow && n >= maxFollowed {
			f.sources[i].unfollowed = true
			continue
		}
		f.attach(ctx, i, first)
	}
}

// lost is where to go on with a container after the page lost its stream. One
// that the page had no line of goes on from the newest line of the others.
func (f *logFeed) lost(name string) (logMark, bool) {
	if !f.timed || len(f.marks) == 0 {
		return logMark{}, false
	}
	if mark, ok := f.marks[name]; ok {
		return mark, true
	}
	var newest time.Time
	for _, mark := range f.marks {
		if mark.at.After(newest) {
			newest = mark.at
		}
	}
	return logMark{at: newest}, true
}

func (f *logFeed) finish(end logEnd) {
	s := f.sources[end.src]
	s.active, s.last, s.lastText, s.endedStatus = false, end.last, end.lastText, s.Status
	if end.err == nil {
		s.read, s.failures = true, 0
		return
	}
	if s.failures++; s.failures == 1 && f.find != nil {
		f.queue.push(logLine{src: end.src, text: "Cannot be read now.", note: true}, f.started)
	}
	s.retryAt = time.Now().Add(min(logScanEvery<<min(s.failures-1, 4), time.Minute))
}

type logSourceView struct {
	Label      string `json:"label"`
	Name       string `json:"name"`
	Service    string `json:"service"`
	Unfollowed bool   `json:"unfollowed,omitempty"`
	Gone       bool   `json:"gone,omitempty"`
}

// serve sends the stream as server-sent events. targets are what there is to
// read now.
func (f *logFeed) serve(ctx context.Context, w http.ResponseWriter, targets []logTarget) {
	ctx, cancel := context.WithCancel(ctx)
	f.started = time.Now()
	f.ended, f.opened = make(chan logEnd), make(chan struct{})
	f.update(ctx, targets, true)
	// Readers hand back before this returns, so none outlives the request.
	defer func() {
		cancel()
		for running := f.running; running > 0; {
			select {
			case <-f.opened:
			case <-f.ended:
				running--
			}
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	// The connection may serve other requests after this one.
	defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()

	said, spoke := "", time.Now()
	write := func(text string) bool {
		spoke = time.Now()
		// A browser that takes nothing for this long is gone.
		_ = rc.SetWriteDeadline(spoke.Add(30 * time.Second))
		if _, err := io.WriteString(w, text); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	event := func(name string, data any) bool {
		body, err := json.Marshal(data)
		if err != nil {
			return false
		}
		if name != "" {
			name = "event: " + name + "\n"
		}
		return write(fmt.Sprintf("%sdata: %s\n\n", name, body))
	}
	sources := func() bool {
		view := struct {
			Untimed bool            `json:"untimed,omitempty"`
			Sources []logSourceView `json:"sources"`
		}{Untimed: !f.timed, Sources: []logSourceView{}}
		for _, s := range f.sources {
			view.Sources = append(view.Sources, logSourceView{Label: s.label, Name: s.Name, Service: s.Service, Unfollowed: s.unfollowed, Gone: s.gone})
		}
		now, _ := json.Marshal(view)
		if string(now) == said {
			return true
		}
		said = string(now)
		return event("sources", view)
	}
	send := func(all bool) bool {
		lines, skipped := f.queue.take(time.Now(), logHold, all)
		if len(lines) == 0 && skipped == 0 {
			return true
		}
		batch := struct {
			Skipped int      `json:"skipped,omitempty"`
			Lines   [][4]any `json:"lines"`
		}{Skipped: skipped, Lines: make([][4]any, len(lines))}
		for i, l := range lines {
			at := ""
			if l.timed {
				at = l.at.Format(time.RFC3339Nano)
			}
			batch.Lines[i] = [4]any{l.src, at, l.text, l.note}
		}
		return event("", batch)
	}
	if !sources() {
		return
	}

	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	found := make(chan []logTarget, 1)
	scanning, scanFailures := false, 0
	nextScan := f.started.Add(logScanEvery)
	failed := make(chan struct{}, 1)
	flushing, unopened := false, f.running
	for {
		if (!f.follow || f.find == nil) && f.running == 0 {
			break
		}
		select {
		case <-ctx.Done():
		case <-f.opened:
			unopened--
			continue
		case end := <-f.ended:
			f.running--
			f.finish(end)
			if f.find == nil && end.err != nil {
				send(true)
				_ = event("stream-error", "Log stream failed. Reload to try again.")
				return
			}
			continue
		case targets := <-found:
			scanning, scanFailures = false, 0
			nextScan = time.Now().Add(logScanEvery)
			before := f.running
			f.update(ctx, targets, false)
			unopened += f.running - before
			if !sources() {
				return
			}
			continue
		case <-failed:
			scanning = false
			scanFailures++
			nextScan = time.Now().Add(min(logScanEvery<<min(scanFailures, 4), time.Minute))
			continue
		case now := <-tick.C:
			if f.follow && f.find != nil && !scanning && now.After(nextScan) {
				scanning = true
				go func() {
					if targets, err := f.find(ctx); err == nil {
						found <- targets
					} else {
						failed <- struct{}{}
					}
				}()
			}
			// A snapshot is sent whole, and a follow starts once the lines from
			// before have all come, so that the first screen is in order.
			if !flushing {
				flushing = f.follow && (now.Sub(f.started) >= logFirstWait || unopened == 0 && now.Sub(f.started) >= logHold && f.queue.backlogQuiet(now, logHold))
			}
			if flushing && !send(false) {
				return
			}
			if now.Sub(spoke) >= logQuiet && !write(":\n\n") {
				return
			}
			continue
		}
		break
	}
	// The time is up, or everything is read. A sign-out ends it too, and then
	// nothing more is sent.
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	if send(true) && sources() {
		_ = event("done", "Stream ended.")
	}
}
