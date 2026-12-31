package web

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
)

// clonePages give Git a stack's files with their versions over its smart
// protocol, and take a push of them (see git_push.go). auth.Middleware lets only
// a token that may read the files reach them, only one that may save them push,
// and nothing while access with Git is off. Every refusal is plain text, which
// Git shows in the terminal.
type clonePages struct {
	*Handler
	// running holds a place for each request that is being answered.
	running chan struct{}

	mu sync.Mutex
	// begun are the clones and fetches that were recorded and have not been sent
	// their files.
	begun map[cloneOf]begun
}

const (
	// cloneTime bounds one request, sending the answer included.
	cloneTime = 2 * time.Minute
	// maxClones is how many requests are answered at once.
	maxClones = 8
	// maxCloneRequest bounds what a fetch sends, also once it is unpacked.
	maxCloneRequest = 2 << 20
)

const (
	cloneSmart   = "Only Git's smart protocol is spoken here."
	cloneFromGit = "This stack's files come from a Git repository. Clone that repository instead."
	cloneNone    = "No version of this stack's files is kept yet. Save or plan the stack in Brine first."
	cloneGone    = "The history was cleared while you were reading it. Fetch again."
)

type cloneOf struct {
	actor string
	stack store.StackID
}

type begun struct {
	count int
	until time.Time
}

func newClonePages(h *Handler) *clonePages {
	return &clonePages{Handler: h, running: make(chan struct{}, maxClones), begun: map[cloneOf]begun{}}
}

func (h *clonePages) routes(r router) {
	// Without the pages' timeouts: each request has its own.
	r.Get("/git/{host}/{name}.git/info/refs", h.refs)
	r.Post("/git/{host}/{name}.git/git-upload-pack", h.uploadPack)
	r.Post("/git/{host}/{name}.git/git-receive-pack", h.receivePack)
}

// refs begins a clone or a fetch. It keeps what was changed outside Brine as a
// version first, so that what is sent is what the stack is now.
func (h *clonePages) refs(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("service") {
	case "git-upload-pack":
	case "git-receive-pack":
		h.receiveRefs(w, r)
		return
	default:
		http.Error(w, cloneSmart, http.StatusForbidden)
		return
	}
	ctx, done, ok := h.answering(w, r)
	if !ok {
		return
	}
	defer done()
	stack, ok := h.cloned(ctx, w, r, cloneFromGit)
	if !ok {
		return
	}
	if stack, ok = h.keepOutside(ctx, w, r, stack.ID, cloneFromGit); !ok {
		return
	}
	protocol := gitProtocol(r)
	advertised, err := h.Versions.Advertise(ctx, stack, protocol)
	if err != nil {
		h.cloneFailed(w, stack, err)
		return
	}
	h.begin(cloneOf{auth.Identity(r), stack.ID})
	audit.Repeats(r.Context()) // an agent may fetch every minute
	w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
	// As git http-backend answers: version 2 says which service it is itself.
	if protocol != "version=2" {
		_, _ = io.WriteString(w, pktLine("# service=git-upload-pack\n")+"0000")
	}
	_, _ = w.Write(advertised)
}

// keepOutside keeps what was changed in a stack's folder without Brine, as the
// next save would, and returns the stack as it is then. A stack that has no
// version yet is given none.
func (h *clonePages) keepOutside(ctx context.Context, w http.ResponseWriter, r *http.Request, id store.StackID, fromGit string) (*store.Stack, bool) {
	// Nothing saves the stack while it is held, so a save that is half written is
	// not taken for a change from outside.
	unlock, admitted := h.readStack(w, r.WithContext(ctx), id)
	if !admitted {
		return nil, false
	}
	defer unlock()
	// Read again, now that it stays as it is.
	stack, ok := h.cloned(ctx, w, r, fromGit)
	if !ok {
		return nil, false
	}
	newest, err := h.Versions.List(ctx, stack, 0, 1)
	switch {
	case err != nil:
		h.cloneFailed(w, stack, err)
		return nil, false
	case len(newest) == 0:
		h.cloneFailed(w, stack, history.ErrNoHistory)
		return nil, false
	}
	// Keeping holds the history alone, so it is asked only of what has changed.
	if now, _, err := h.Versions.Now(stack); err == nil && now.Digest == newest[0].Digest {
		return stack, true
	}
	if _, err := h.Versions.KeepNow(ctx, stack, history.Version{How: history.Outside}); err != nil {
		log.Printf("clone of %s: %v", stack.Name, err)
		why := "The files as they are now cannot be kept as a version, so nothing was sent. The History tab of the stack says why."
		if h.recordedMissing(stack) {
			why = "Recorded files of the stack are missing, so nothing was sent. Restore a version on the History tab of the stack to put it right."
		}
		http.Error(w, why, http.StatusInternalServerError)
		return nil, false
	}
	return stack, true
}

// uploadPack answers one request of a clone or a fetch. It adds no version: what
// it sends is what refs advertised, or has that as an earlier one.
func (h *clonePages) uploadPack(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/x-git-upload-pack-request" {
		http.Error(w, cloneSmart, http.StatusUnsupportedMediaType)
		return
	}
	request, status, why := cloneRequest(w, r)
	if why != "" {
		http.Error(w, why, status)
		return
	}
	ctx, done, ok := h.answering(w, r)
	if !ok {
		return
	}
	defer done()
	stack, ok := h.cloned(ctx, w, r, cloneFromGit)
	if !ok {
		return
	}
	answer, err := h.Versions.Fetch(ctx, stack, gitProtocol(r), request)
	if errors.Is(err, history.ErrGone) {
		audit.Failed(w)
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = io.WriteString(w, pktLine("ERR "+cloneGone+"\n"))
		return
	}
	if err != nil {
		h.cloneFailed(w, stack, err)
		return
	}
	defer answer.Close()
	sends := holdsPack(answer)
	size, err := answer.Seek(0, io.SeekEnd)
	if err == nil {
		_, err = answer.Seek(0, io.SeekStart)
	}
	if err != nil {
		h.cloneFailed(w, stack, err)
		return
	}
	// A clone or a fetch is recorded where it begins. One that asks for files
	// without that is recorded here.
	if !sends || h.wasBegun(cloneOf{auth.Identity(r), stack.ID}) {
		audit.Quiet(r.Context())
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, answer)
}

// answering takes a place for r and bounds its time, sending included. done
// gives both back.
func (h *clonePages) answering(w http.ResponseWriter, r *http.Request) (context.Context, func(), bool) {
	select {
	case h.running <- struct{}{}:
	default:
		w.Header().Set("Retry-After", "5")
		http.Error(w, "Too many clones and fetches are running. Try again in a moment.", http.StatusServiceUnavailable)
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), cloneTime)
	// A client that stops reading holds its place no longer than this.
	sending := http.NewResponseController(w)
	_ = sending.SetWriteDeadline(time.Now().Add(cloneTime))
	return ctx, func() {
		// The next request of the connection has no deadline of this one's.
		if sending.Flush() == nil {
			_ = sending.SetWriteDeadline(time.Time{})
		}
		cancel()
		<-h.running
	}, true
}

// cloned is the workspace stack the address names, of which there is a history
// to read. fromGit is what is said of a stack that has its files from Git.
func (h *clonePages) cloned(ctx context.Context, w http.ResponseWriter, r *http.Request, fromGit string) (*store.Stack, bool) {
	stack, err := h.stackNamed(r)
	switch {
	case errors.Is(err, store.ErrStackNotFound) || err != nil && store.ValidateStackName(chi.URLParam(r, "name")) != nil:
		http.Error(w, auth.NoSuchStack, http.StatusNotFound)
	case err != nil:
		log.Printf("clone: %v", err)
		http.Error(w, "The stack cannot be read. Brine's log says why.", http.StatusInternalServerError)
	case stack.Git != nil:
		http.Error(w, fromGit, http.StatusForbidden)
	default:
		if err := h.Versions.Available(ctx); err != nil {
			h.cloneFailed(w, stack, err)
			return nil, false
		}
		return stack, true
	}
	return nil, false
}

// cloneFailed says why nothing is sent.
func (h *clonePages) cloneFailed(w http.ResponseWriter, stack *store.Stack, err error) {
	switch {
	case errors.Is(err, history.ErrNoHistory):
		http.Error(w, cloneNone, http.StatusNotFound)
	case errors.Is(err, history.ErrNotFetch):
		http.Error(w, "That is not a request of a clone or a fetch.", http.StatusBadRequest)
	case errors.Is(err, history.ErrTooBig):
		http.Error(w, "The history is too big to send. Clear the old versions on the History tab of the stack.", http.StatusInsufficientStorage)
	case errors.Is(err, history.ErrOff):
		http.Error(w, historyProblem(stack.Name, err), http.StatusServiceUnavailable)
	default:
		log.Printf("clone of %s: %v", stack.Name, err)
		http.Error(w, "The versions of the files cannot be read. Brine's log says why.", http.StatusInternalServerError)
	}
}

// begin notes a clone or a fetch that was recorded where it began.
func (h *clonePages) begin(of cloneOf) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for k, b := range h.begun {
		if now.After(b.until) {
			delete(h.begun, k)
		}
	}
	h.begun[of] = begun{h.begun[of].count + 1, now.Add(cloneTime)}
}

// wasBegun takes one of what begin noted.
func (h *clonePages) wasBegun(of cloneOf) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.begun[of]
	if b.count == 0 || time.Now().After(b.until) {
		return false
	}
	b.count--
	h.begun[of] = b
	return true
}

// gitProtocol is the protocol version the client speaks, "" for 0 and for one
// that is not known. Nothing else a client says reaches Git's environment.
func gitProtocol(r *http.Request) string {
	switch p := r.Header.Get("Git-Protocol"); p {
	case "version=1", "version=2":
		return p
	}
	return ""
}

// cloneRequest reads the body of a fetch, which Git may have gzipped.
func cloneRequest(w http.ResponseWriter, r *http.Request) (body []byte, status int, why string) {
	const tooLarge = "The request is too large."
	var in io.Reader = http.MaxBytesReader(w, r.Body, maxCloneRequest)
	read := func() ([]byte, error) {
		switch r.Header.Get("Content-Encoding") {
		case "", "identity":
		case "gzip", "x-gzip":
			unpacked, err := gzip.NewReader(in)
			if err != nil {
				return nil, err
			}
			in = io.LimitReader(unpacked, maxCloneRequest+1)
		default:
			return nil, errors.New("unknown encoding")
		}
		return io.ReadAll(in)
	}
	body, err := read()
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large) || len(body) > maxCloneRequest:
		return nil, http.StatusRequestEntityTooLarge, tooLarge
	case err != nil:
		return nil, http.StatusBadRequest, "The request could not be read."
	}
	return body, 0, ""
}

func pktLine(text string) string { return fmt.Sprintf("%04x%s", len(text)+4, text) }

// holdsPack reports whether the answer to a fetch sends objects. One that cannot
// be told is taken to.
func holdsPack(answer io.Reader) bool {
	in := bufio.NewReader(answer)
	for {
		head := make([]byte, 4)
		switch _, err := io.ReadFull(in, head); {
		case errors.Is(err, io.EOF):
			return false
		case err != nil || string(head) == "PACK": // as it is sent without a side band
			return true
		}
		size, err := strconv.ParseUint(string(head), 16, 32)
		if err != nil || size == 3 {
			return true
		}
		if size < 4 {
			continue
		}
		line := make([]byte, size-4)
		if _, err := io.ReadFull(in, line); err != nil || bytes.HasPrefix(line, []byte("\x01PACK")) {
			return true
		}
	}
}
