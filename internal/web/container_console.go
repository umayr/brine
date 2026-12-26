package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/switches"
)

// consolePages open a shell in a container.
type consolePages struct {
	*Handler
	local *localConsole // nil where consoles are off
}

func (h *consolePages) routes(r router) {
	if h.local == nil {
		return
	}
	r.Post("/web/containers/{id}/console", h.consoleLaunch)
	r.Get("/web/containers/{id}/console", h.consoleAttach)
	r.Post("/web/hosts/{host}/containers/{id}/console", h.hostConsoleLaunch)
	r.Get("/web/hosts/{host}/containers/{id}/console", h.hostConsoleAttach)
}

const (
	consoleProtocol  = "brine-console.v1"
	consoleTTL       = agentapi.ConsoleTTL
	consoleMaxInput  = agentapi.ConsoleMaxInputBytes
	consoleMaxOutput = agentapi.ConsoleMaxOutputBytes
	consoleFrameSize = agentapi.ConsoleFrameBytes
)

// localConsole holds what every console needs: the tickets and the end of
// every attachment. local is the switch for Brine's own machine; a paired host
// has its own permission. secure is whether Brine is served over HTTPS.
type localConsole struct {
	local, secure bool
	// switches say whether local is on now.
	switches *switches.Switches
	// idle closes a console with nothing typed or printed for this long. A
	// test sets a shorter one before the server starts.
	idle     time.Duration
	ctx      context.Context
	stop     context.CancelFunc
	launches consoleLaunchGate
}

// Console lets signed-in owners open a shell in a container of a host that
// permits it.
type Console struct {
	Local  bool // also in the containers of Brine's own machine
	Secure bool // Brine is served over HTTPS
}

func newLocalConsole(c Console, eng engine.Engine) *localConsole {
	ctx, cancel := context.WithCancel(context.Background())
	return &localConsole{local: c.Local && engine.Offers[engine.ContainerConsoleOpener](eng), secure: c.Secure, idle: agentapi.ConsoleIdle, ctx: ctx, stop: cancel}
}

// here is whether there are consoles on Brine's own machine now.
func (c *localConsole) here() bool { return c != nil && c.local && c.switches.On(switches.Console) }

// whileHere calls end once the console on this machine is switched off, unless
// ctx ends first.
func (c *localConsole) whileHere(ctx context.Context, end func()) {
	for {
		changed := c.switches.Changed()
		if !c.here() {
			end()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

// CloseLocalConsole cancels hijacked attachments, which HTTP shutdown does not manage.
func (h *Handler) CloseLocalConsole() {
	if h.console.local != nil {
		h.console.local.stop()
	}
}

// servable is whether a console can be used at the address of this request:
// Brine over HTTPS, or plain HTTP on a literal loopback address.
func (c *localConsole) servable(r *http.Request) bool {
	if c == nil || c.ctx.Err() != nil {
		return false
	}
	if c.secure {
		return true
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// allowsRequest wants the Origin to be exactly the address the request is for.
func (c *localConsole) allowsRequest(r *http.Request) bool {
	if !c.servable(r) || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return false
	}
	origin := "http://" + r.Host
	if c.secure {
		origin = "https://" + r.Host
	}
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == origin
}

// consoleShown is whether the Console button belongs on a page: a signed-in
// owner at a usable address, and consoles offered where the containers are.
// host is a paired host's ID, or "" for Brine's own machine.
func (h *consolePages) consoleShown(r *http.Request, host string) bool {
	if !h.local.servable(r) || !auth.CookieAuthenticated(r) || !auth.IsOwner(r) {
		return false
	}
	if host == "" {
		return h.local.here()
	}
	if h.fleet == nil {
		return false
	}
	paired, ok := h.fleet.dir.Get(host)
	return ok && hostConsoleOffered(paired)
}

func (h *consolePages) consoleLaunch(w http.ResponseWriter, r *http.Request) {
	if !h.local.here() {
		http.NotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	h.launchConsole(w, r, id, id)
}

// launchConsole issues the one-time ticket for a console. subject is what the
// ticket is bound to: the container ID here, and the host and ID for a host.
func (h *consolePages) launchConsole(w http.ResponseWriter, r *http.Request, id, subject string) {
	w.Header().Set("Cache-Control", "no-store")
	// With --secure-cookies a page over plain HTTP cannot open a console. The
	// dialog shows the text of a 409, so it can say why.
	if h.local.secure && h.local.servable(r) && r.Header.Get("Origin") == "http://"+r.Host {
		http.Error(w, "Console needs Brine opened over HTTPS when --secure-cookies is set", http.StatusConflict)
		return
	}
	if !h.local.allowsRequest(r) || r.Header.Get("X-CSRF-Token") == "" {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return
	}
	live, done, ok := h.Auth.SessionContext(r)
	if !ok {
		http.Error(w, "Console requires a signed-in browser", http.StatusForbidden)
		return
	}
	defer done()
	if !engine.IsConsoleContainerID(id) || live.Err() != nil {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return
	}
	ticket, ok := h.local.launches.issueFor(h.Auth.SessionLife(r), subject, h.Auth.CSRFFor(r), time.Now())
	if !ok {
		http.Error(w, "Console busy; close the current attachment or let its launch expire", http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Ticket string `json:"ticket"`
	}{Ticket: ticket})
}

func requestConsoleTicket(r *http.Request) string {
	protocols := r.Header.Values("Sec-WebSocket-Protocol")
	if len(protocols) != 1 {
		return ""
	}
	protocol, ticket, ok := strings.Cut(protocols[0], ",")
	if !ok || strings.TrimSpace(protocol) != consoleProtocol {
		return ""
	}
	ticket, ok = strings.CutPrefix(strings.TrimSpace(ticket), "ticket.")
	if !ok || len(ticket) != 43 {
		return ""
	}
	return ticket
}

func (h *consolePages) consoleAttach(w http.ResponseWriter, r *http.Request) {
	if !h.local.here() {
		http.NotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	// Switching it off ends the consoles that are open.
	ctx, end := context.WithCancel(r.Context())
	defer end()
	go h.local.whileHere(ctx, end)
	h.attachConsole(w, r.WithContext(ctx), id, id, "local console", func(ctx context.Context) (io.ReadWriteCloser, error) {
		opener, ok := h.Agent.Engine().(engine.ContainerConsoleOpener)
		if !ok {
			return nil, errors.New("no console")
		}
		return opener.OpenContainerConsole(ctx, id)
	})
}

// attachConsole claims the ticket and bridges the browser to the console that
// open returns. what names the console in the log, with no input or output.
func (h *consolePages) attachConsole(w http.ResponseWriter, r *http.Request, id, subject, what string, open func(context.Context) (io.ReadWriteCloser, error)) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.local.allowsRequest(r) || !engine.IsConsoleContainerID(id) {
		http.Error(w, "Console attachment unavailable", http.StatusForbidden)
		return
	}
	live, done, ok := h.Auth.SessionContext(r)
	if !ok {
		http.Error(w, "Console requires a signed-in browser", http.StatusForbidden)
		return
	}
	defer done()
	ticket := requestConsoleTicket(r)
	release, ok := h.local.launches.claim(ticket, subject, h.Auth.CSRFFor(r), time.Now())
	if !ok {
		http.Error(w, "Invalid or expired console launch", http.StatusForbidden)
		return
	}
	defer release()
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{consoleProtocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(consoleFrameSize)
	ctx, cancel := context.WithTimeout(live, consoleTTL)
	defer cancel()
	stop := context.AfterFunc(h.local.ctx, cancel)
	defer stop()

	actor := h.Auth.User(r)
	log.Printf("%s launch actor=%q container=%s", what, actor, id)
	if ctx.Err() != nil {
		log.Printf("%s unavailable actor=%q container=%s", what, actor, id)
		release() // before the browser can see the refusal, so its retry is not "busy"
		_ = ws.Close(websocket.StatusPolicyViolation, "Console unavailable")
		return
	}
	stream, err := open(ctx)
	if err != nil {
		log.Printf("%s unavailable actor=%q container=%s", what, actor, id)
		release() // before the browser can see the refusal, so its retry is not "busy"
		_ = ws.Close(websocket.StatusPolicyViolation, engine.ConsoleRefusalOf(err.Error()).Error())
		return
	}
	defer log.Printf("%s attachment closed actor=%q container=%s", what, actor, id)
	// "ready resizable" lets the browser fit the terminal to its box and send its
	// size; after a plain "ready" the browser keeps the shell's fixed 80x24.
	ready := "ready"
	if _, ok := stream.(engine.ConsoleResizer); ok {
		ready = "ready resizable"
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(ready)); err != nil {
		_ = stream.Close()
		return
	}
	bridgeConsole(ctx, cancel, ws, stream, release, h.local.idle)
}

// consoleSize is the browser's text frame: the terminal's size in cells.
type consoleSize struct {
	Columns uint32 `json:"columns"`
	Rows    uint32 `json:"rows"`
}

// consoleSizeFrameMax bounds a size frame before it is parsed. The longest
// valid one, {"columns":500,"rows":200}, is 26 bytes.
const consoleSizeFrameMax = 64

// parseConsoleSize reads a size frame. Only the exact form the browser sends is
// accepted, {"columns":N,"rows":N}: no other field, key spelling, spacing or
// padding, so a frame costs what it is charged.
func parseConsoleSize(frame []byte) (consoleSize, bool) {
	var size consoleSize
	if len(frame) > consoleSizeFrameMax || json.Unmarshal(frame, &size) != nil || !agentapi.ValidConsoleSize(size.Columns, size.Rows) {
		return consoleSize{}, false
	}
	if canonical, err := json.Marshal(size); err != nil || !bytes.Equal(canonical, frame) {
		return consoleSize{}, false
	}
	return size, true
}

// resizeConsole applies a size. A stream that cannot be resized keeps its size,
// and the browser's terminal stays at 80x24.
func resizeConsole(ctx context.Context, stream io.ReadWriteCloser, size consoleSize) {
	if resizer, ok := stream.(engine.ConsoleResizer); ok {
		_ = resizer.ResizeConsole(ctx, uint(size.Columns), uint(size.Rows))
	}
}

// bridgeConsole copies both ways until either side ends. It frees the console
// slot once the container's stream is closed and before the browser is told, so
// a person who sees the console end can start the next at once. Binary frames
// from the browser are input; a text frame is a consoleSize. A console with
// nothing typed or printed for idleAfter is closed.
func bridgeConsole(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, stream io.ReadWriteCloser, release func(), idleAfter time.Duration) {
	done := make(chan struct{}, 2)
	var active atomic.Int64 // when bytes last moved
	active.Store(time.Now().UnixNano())
	go func() {
		defer func() { done <- struct{}{} }()
		remaining := consoleMaxInput
		var last consoleSize
		for {
			kind, buf, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText {
				size, ok := parseConsoleSize(buf)
				if !ok || remaining < agentapi.ConsoleSizeBytes {
					return
				}
				remaining -= agentapi.ConsoleSizeBytes
				if size != last { // the same size again changes nothing
					resizeConsole(ctx, stream, size)
					last = size
				}
				continue
			}
			if kind != websocket.MessageBinary || len(buf) > remaining {
				return
			}
			remaining -= len(buf)
			active.Store(time.Now().UnixNano())
			if n, err := stream.Write(buf); err != nil || n != len(buf) {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		remaining := consoleMaxOutput
		var buf [consoleFrameSize]byte
		for remaining > 0 {
			n, err := stream.Read(buf[:min(len(buf), remaining)])
			if n > 0 {
				remaining -= n
				active.Store(time.Now().UnixNano())
				if ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	waiting, idle := 2, false
	timer := time.NewTimer(idleAfter)
	defer timer.Stop()
wait:
	for {
		select {
		case <-done:
			waiting--
		case <-ctx.Done():
		case <-timer.C:
			if quiet := time.Since(time.Unix(0, active.Load())); quiet < idleAfter {
				timer.Reset(idleAfter - quiet)
				continue
			}
			idle = true
		}
		break wait
	}
	if !idle {
		cancel()
	}
	_ = stream.Close()
	release()
	if idle {
		// Before cancel, which would drop the connection with no reason.
		_ = ws.Close(websocket.StatusPolicyViolation, "Console closed: nothing typed or printed for "+strconv.Itoa(int(idleAfter.Minutes()))+" minutes.")
		cancel()
	}
	_ = ws.CloseNow()
	for range waiting {
		<-done
	}
}
