package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

const (
	consoleProtocol  = "brine-console.v1"
	consoleTTL       = agentapi.ConsoleTTL
	consoleMaxInput  = agentapi.ConsoleMaxInputBytes
	consoleMaxOutput = agentapi.ConsoleMaxOutputBytes
	consoleFrameSize = agentapi.ConsoleFrameBytes
)

// localConsole is Brine's console switch: the browser origin it accepts, the
// tickets it issues and the end of every attachment. local is whether Brine's
// own engine may offer consoles too; host consoles need only the switch.
type localConsole struct {
	origin, host string
	local        bool
	ctx          context.Context
	stop         context.CancelFunc
	launches     consoleLaunchGate
}

// EnableLocalConsole is startup-only and accepts the validated browser origin.
func (h *Handler) EnableLocalConsole(origin string) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || h.auth == nil || !h.auth.Enabled() {
		return
	}
	local := h.engine == "docker" && h.agent != nil && engine.Offers[engine.ContainerConsoleOpener](h.agent.Engine())
	ctx, cancel := context.WithCancel(context.Background())
	h.localConsole = &localConsole{origin: origin, host: u.Host, local: local, ctx: ctx, stop: cancel}
}

// CloseLocalConsole cancels hijacked attachments, which HTTP shutdown does not manage.
func (h *Handler) CloseLocalConsole() {
	if h.localConsole != nil {
		h.localConsole.stop()
	}
}

func (c *localConsole) allowsRequest(r *http.Request) bool {
	if c == nil || c.ctx.Err() != nil || r.Host != c.host || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return false
	}
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == c.origin
}

func (h *Handler) consoleLaunch(w http.ResponseWriter, r *http.Request) {
	if !h.localConsole.local {
		http.NotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	h.launchConsole(w, r, id, id)
}

// launchConsole issues the one-time ticket for a console. subject is what the
// ticket is bound to: the container ID here, and the host and ID for a host.
func (h *Handler) launchConsole(w http.ResponseWriter, r *http.Request, id, subject string) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.localConsole.allowsRequest(r) || r.Header.Get("X-CSRF-Token") == "" {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return
	}
	live, done, ok := h.auth.SessionContext(r)
	if !ok {
		http.Error(w, "Console requires a signed-in browser", http.StatusForbidden)
		return
	}
	defer done()
	if !engine.IsConsoleContainerID(id) || live.Err() != nil {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return
	}
	ticket, ok := h.localConsole.launches.issue(subject, h.auth.CSRFFor(r), time.Now())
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

func (h *Handler) consoleAttach(w http.ResponseWriter, r *http.Request) {
	if !h.localConsole.local {
		http.NotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	h.attachConsole(w, r, id, id, "local console", func(ctx context.Context) (io.ReadWriteCloser, error) {
		opener, ok := h.agent.Engine().(engine.ContainerConsoleOpener)
		if !ok {
			return nil, errors.New("no console")
		}
		return opener.OpenContainerConsole(ctx, id)
	})
}

// attachConsole claims the ticket and bridges the browser to the console that
// open returns. what names the console in the log, with no input or output.
func (h *Handler) attachConsole(w http.ResponseWriter, r *http.Request, id, subject, what string, open func(context.Context) (io.ReadWriteCloser, error)) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.localConsole.allowsRequest(r) || !engine.IsConsoleContainerID(id) {
		http.Error(w, "Console attachment unavailable", http.StatusForbidden)
		return
	}
	live, done, ok := h.auth.SessionContext(r)
	if !ok {
		http.Error(w, "Console requires a signed-in browser", http.StatusForbidden)
		return
	}
	defer done()
	ticket := requestConsoleTicket(r)
	release, ok := h.localConsole.launches.claim(ticket, subject, h.auth.CSRFFor(r), time.Now())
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
	stop := context.AfterFunc(h.localConsole.ctx, cancel)
	defer stop()

	actor := h.auth.User(r)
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
		_ = ws.Close(websocket.StatusPolicyViolation, "Container not eligible or unavailable")
		return
	}
	defer log.Printf("%s attachment closed actor=%q container=%s", what, actor, id)
	// "ready resizable" lets the browser fit the terminal to its box and send its
	// size; after a plain "ready" (an agent older than resizing) the browser keeps
	// the shell's fixed 80x24.
	ready := "ready"
	if _, ok := stream.(engine.ConsoleResizer); ok {
		ready = "ready resizable"
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(ready)); err != nil {
		_ = stream.Close()
		return
	}
	bridgeConsole(ctx, cancel, ws, stream, release)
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
// from the browser are input; a text frame is a consoleSize.
func bridgeConsole(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, stream io.ReadWriteCloser, release func()) {
	done := make(chan struct{}, 2)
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
				if ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	waiting := 2
	select {
	case <-done:
		waiting--
	case <-ctx.Done():
	}
	cancel()
	_ = stream.Close()
	release()
	_ = ws.CloseNow()
	for range waiting {
		<-done
	}
}
