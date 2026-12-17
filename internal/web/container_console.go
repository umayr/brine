package web

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/engine"
)

const (
	consoleProtocol  = "brine-console.v1"
	consoleTTL       = 10 * time.Minute
	consoleMaxInput  = 1 << 20
	consoleMaxOutput = 4 << 20
	consoleFrameSize = 4096
)

type localConsole struct {
	origin, host string
	ctx          context.Context
	stop         context.CancelFunc
	launches     consoleLaunchGate
}

// EnableLocalConsole is startup-only and accepts the validated browser origin.
func (h *Handler) EnableLocalConsole(origin string) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || h.engine != "docker" || h.auth == nil || !h.auth.Enabled() || h.agent == nil {
		return
	}
	if !engine.Offers[engine.ContainerConsoleOpener](h.agent.Engine()) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.localConsole = &localConsole{origin: origin, host: u.Host, ctx: ctx, stop: cancel}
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
	id := chi.URLParam(r, "id")
	if !engine.IsConsoleContainerID(id) || live.Err() != nil {
		http.Error(w, "Console launch unavailable", http.StatusForbidden)
		return
	}
	ticket, ok := h.localConsole.launches.issue(id, h.auth.CSRFFor(r), time.Now())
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
	w.Header().Set("Cache-Control", "no-store")
	if !h.localConsole.allowsRequest(r) || !engine.IsConsoleContainerID(chi.URLParam(r, "id")) {
		http.Error(w, "Console attachment unavailable", http.StatusForbidden)
		return
	}
	live, done, ok := h.auth.SessionContext(r)
	if !ok {
		http.Error(w, "Console requires a signed-in browser", http.StatusForbidden)
		return
	}
	defer done()
	id := chi.URLParam(r, "id")
	ticket := requestConsoleTicket(r)
	release, ok := h.localConsole.launches.claim(ticket, id, h.auth.CSRFFor(r), time.Now())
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
	log.Printf("local console launch actor=%q container=%s", actor, id)
	opener, ok := h.agent.Engine().(engine.ContainerConsoleOpener)
	if !ok || ctx.Err() != nil {
		log.Printf("local console unavailable actor=%q container=%s", actor, id)
		_ = ws.Close(websocket.StatusPolicyViolation, "Console unavailable")
		return
	}
	stream, err := opener.OpenContainerConsole(ctx, id)
	if err != nil {
		log.Printf("local console unavailable actor=%q container=%s", actor, id)
		_ = ws.Close(websocket.StatusPolicyViolation, "Container not eligible or unavailable")
		return
	}
	defer log.Printf("local console attachment closed actor=%q container=%s", actor, id)
	if err := ws.Write(ctx, websocket.MessageText, []byte("ready")); err != nil {
		_ = stream.Close()
		return
	}
	bridgeConsole(ctx, cancel, ws, stream)
}

func bridgeConsole(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, stream io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		remaining := consoleMaxInput
		for {
			kind, buf, err := ws.Read(ctx)
			if err != nil || kind != websocket.MessageBinary || len(buf) > remaining {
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
	_ = ws.CloseNow()
	for range waiting {
		<-done
	}
}
