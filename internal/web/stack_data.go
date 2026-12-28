package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// filePages are the Files tab of a stack, with its containers' data, and who may
// open it.
type filePages struct {
	*Handler
	settings *hostdeploy.FileSettingsStore
}

func (h *filePages) routes(r router) {
	r.Get("/settings/files", h.settingsFiles)
	r.Post("/settings/files", h.saveFiles)
	r.Post("/web/stacks/{host}/{name}/data", h.dataList)
	r.Post("/web/stacks/{host}/{name}/data/view", h.dataView)
	r.Post("/web/stacks/{host}/{name}/data/download", h.dataDownload)
}

// The Files tab: what a stack's containers have stored. It is for an owner in a
// browser session, and there only while Settings → Files allows the stack's host.
// A path is sent in the body, so that it is in no address.

const (
	// maxDataView is the longest text shown in the page.
	maxDataView = 256 << 10
	// dataListFor is past the agent's own bounds on a listing.
	dataListFor = 140 * time.Second
	// dataStall is how long a download waits for a browser that takes nothing.
	dataStall = time.Minute
)

// dataFilesOpen reports whether the stack's page has the tab.
func (h *filePages) dataFilesOpen(r *http.Request, stack *store.Stack) bool {
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		return false
	}
	settings, err := h.fileSettings()
	id, deploys := h.Deploys.Host(stack)
	return err == nil && deploys && settings.Allows(id)
}

type dataPage struct {
	pageData
	Ref             string
	Stack, HostName string
	// Kind, Place and Path are what was asked for, empty for all places. Path is
	// as the forms send it, and Name as it is shown.
	Kind, Place, Path, Name string
	// Moved is set once a person has gone somewhere in the tab.
	Moved         bool
	Crumbs        []dataCrumb
	Places        []dataPlace
	Rows          []dataRow
	Listed, More  bool
	Limit         int64
	Text, Problem string
	Viewed        bool
}

type dataCrumb struct{ Name, Path string }

type dataPlace struct {
	Kind, Name, Shown, Closed string
	Mounts                    []string
}

type dataRow struct {
	Name, Kind, Path, Target string
	Size                     int64
	Modified                 time.Time
	Viewable, TooLarge       bool
}

// dataAt is a request for something in a stack's data.
type dataAt struct {
	host  string
	limit uint64
	stack store.StackID
	ref   *agentapi.FileRef
	page  *dataPage
}

func (a dataAt) path() string { return string(a.ref.GetPath()) }

// dataRequest admits a request, or answers it.
func (h *filePages) dataRequest(w http.ResponseWriter, r *http.Request) (*dataAt, bool) {
	if !ownerHere(w, r) {
		return nil, false
	}
	settings, err := h.fileSettings()
	if err != nil || !settings.On {
		http.NotFound(w, r)
		return nil, false
	}
	stack, err := h.stackNamed(r)
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	id, deploys := h.Deploys.Host(stack)
	if !deploys || !settings.Allows(id) {
		http.NotFound(w, r)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if r.ParseForm() != nil {
		http.Error(w, "The form could not be read.", http.StatusBadRequest)
		return nil, false
	}
	in, err := base64.RawURLEncoding.DecodeString(r.PostForm.Get("path"))
	if err != nil {
		http.Error(w, "The path could not be read.", http.StatusBadRequest)
		return nil, false
	}
	audit.NoteTarget(r.Context(), id, "", "")
	ref := &agentapi.FileRef{Stack: stack.Name, Kind: r.PostForm.Get("kind"), Name: r.PostForm.Get("name"), Path: in}
	at := &dataAt{host: id, limit: settings.MaxBytes, stack: stack.ID, ref: ref}
	at.page = &dataPage{pageData: h.head(r, "stacks").under("/stacks"), Stack: stack.Name, Ref: h.at(stack), HostName: h.hostName(id), Limit: int64(settings.MaxBytes),
		Kind: ref.Kind, Place: ref.Name, Path: dataPath(string(in)), Moved: r.PostForm.Has("kind")}
	at.page.CSRF = h.Auth.CSRFFor(r)
	if ref.Kind != "" {
		at.page.Crumbs = []dataCrumb{{Name: placeName(ref.Kind, ref.Name)}}
		so := ""
		for part := range strings.SplitSeq(string(in), "/") {
			if part != "" {
				so = path.Join(so, part)
				at.page.Crumbs = append(at.page.Crumbs, dataCrumb{shownName(part), dataPath(so)})
			}
		}
		at.page.Name = at.page.Crumbs[len(at.page.Crumbs)-1].Name
	}
	return at, true
}

// note records what is read. The content never is.
func (a dataAt) note(ctx context.Context) {
	audit.NotePath(ctx, a.ref.GetKind()+" "+shownName(a.ref.GetName())+": /"+shownName(a.path()))
}

func dataPath(raw string) string { return base64.RawURLEncoding.EncodeToString([]byte(raw)) }

// shownName is a name as it is, or quoted with escapes when some of it would not
// show, or would show as something else.
func shownName(raw string) string {
	for _, r := range raw {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return strconv.Quote(raw)
		}
	}
	return raw
}

// placeName is the name of a volume or folder. "." is the stack's data folder.
func placeName(kind, name string) string {
	if kind == string(host.Folder) && name == "." {
		return "the stack's data folder"
	}
	return shownName(name)
}

func (h *filePages) dataList(w http.ResponseWriter, r *http.Request) {
	at, ok := h.dataRequest(w, r)
	if !ok {
		return
	}
	audit.Repeats(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), dataListFor)
	defer cancel()
	var err error
	if at.ref.Kind == "" {
		err = h.dataPlaces(ctx, at)
	} else {
		err = h.dataFolder(ctx, at)
	}
	if err != nil {
		at.page.Problem = dataProblem(ctx, at.page.HostName, err)
		audit.Failed(w)
	}
	h.render(w, "stack-data", at.page)
}

func (h *filePages) dataPlaces(ctx context.Context, at *dataAt) error {
	places, err := h.Deploys.Requests.FilePlaces(ctx, at.host, at.stack)
	if err != nil {
		return err
	}
	at.page.Listed = true
	for _, p := range places {
		out := dataPlace{Kind: p.GetKind(), Name: p.GetName(), Shown: placeName(p.GetKind(), p.GetName()), Closed: p.GetClosed()}
		if p.GetUnnamed() {
			out.Shown = "unnamed, " + shortID(p.GetName())
		}
		for _, m := range p.GetMounts() {
			out.Mounts = append(out.Mounts, m.GetService()+" at "+shownName(m.GetTarget()))
		}
		at.page.Places = append(at.page.Places, out)
	}
	return nil
}

func (h *filePages) dataFolder(ctx context.Context, at *dataAt) error {
	entries, more, err := h.Deploys.Requests.ListFiles(ctx, at.host, at.ref)
	if err != nil {
		return err
	}
	at.page.Listed, at.page.More = true, more
	for _, e := range entries {
		at.page.Rows = append(at.page.Rows, dataRow{Name: shownName(string(e.GetName())), Kind: e.GetKind(), Path: dataPath(path.Join(at.path(), string(e.GetName()))),
			Target: shownName(string(e.GetTarget())), Size: int64(e.GetSizeBytes()), Modified: e.GetModifiedAt().AsTime(),
			Viewable: e.GetSizeBytes() <= maxDataView, TooLarge: e.GetSizeBytes() > at.limit})
	}
	return nil
}

var errNotShown = errors.New("only a file can be shown")

// dataView shows a short text.
func (h *filePages) dataView(w http.ResponseWriter, r *http.Request) {
	at, ok := h.dataRequest(w, r)
	if !ok {
		return
	}
	at.note(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), dataListFor)
	defer cancel()
	var text bytes.Buffer
	err := h.Deploys.Requests.ReadFiles(ctx, at.host, at.ref, min(at.limit, maxDataView), func(e *agentapi.FileEntry) error {
		if e.GetKind() != host.FileKindFile {
			return errNotShown
		}
		return nil
	}, &text)
	switch {
	case errors.Is(err, errNotShown):
		at.page.Problem = "Only a file can be shown."
	case err != nil:
		at.page.Problem = dataProblem(ctx, at.page.HostName, err)
	case store.IsBinary(text.Bytes()):
		at.page.Problem = "This is a binary file, not text. Download it to open it."
	default:
		at.page.Text, at.page.Viewed = text.String(), true
	}
	if err != nil {
		audit.Failed(w)
	}
	h.render(w, "stack-data", at.page)
}

// dataDownload sends a file as it is, or a folder as a tar archive. One that ends
// early breaks the connection, so that the browser reports a failed download.
func (h *filePages) dataDownload(w http.ResponseWriter, r *http.Request) {
	at, ok := h.dataRequest(w, r)
	if !ok {
		return
	}
	at.note(r.Context())
	out := &dataSender{w: w, control: http.NewResponseController(w)}
	err := h.Deploys.Requests.ReadFiles(r.Context(), at.host, at.ref, at.limit, func(e *agentapi.FileEntry) error {
		name := string(e.GetName())
		if e.GetKind() == host.FileKindFolder {
			name += ".tar"
		}
		httpx.AttachmentHeaders(w, name)
		if e.GetKind() == host.FileKindFile {
			w.Header().Set("Content-Length", strconv.FormatUint(e.GetSizeBytes(), 10))
		}
		out.begun = true
		return nil
	}, out)
	switch {
	case err == nil:
		_ = out.control.SetWriteDeadline(time.Time{}) // the connection is used again
	case out.begun:
		panic(http.ErrAbortHandler)
	default:
		at.page.Problem = dataProblem(r.Context(), at.page.HostName, err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		h.render(w, "stacks/data-refused.html", at.page)
	}
}

type dataSender struct {
	w       http.ResponseWriter
	control *http.ResponseController
	begun   bool
}

func (s *dataSender) Write(p []byte) (int, error) {
	_ = s.control.SetWriteDeadline(time.Now().Add(dataStall))
	return s.w.Write(p)
}

// dataProblem says why the host did not open something.
func dataProblem(ctx context.Context, name string, err error) string {
	var refused *hostdeploy.Refused
	switch {
	case errors.As(err, &refused):
		if refused.Refusal.GetReason() == string(host.ReasonStackBusy) {
			return "Something else is being done with this stack on " + name + ". Try again when it has ended."
		}
		return "This cannot be opened: " + cmp.Or(refused.Refusal.GetDetail(), refused.Refusal.GetReason()) + "."
	case agentapi.ReasonOf(err) == agentapi.ReasonBusy:
		return "Another listing or download is running on " + name + ", and only one runs at a time. Try again when it has ended."
	case errors.Is(err, hostdeploy.ErrFileTooLarge):
		return name + " sent more of this file than the limit allows, so it was not read."
	case errors.Is(err, hosts.ErrNotConnected):
		return name + " is not connected."
	case errors.Is(err, hostdeploy.ErrNotDeployable):
		return "The agent on " + name + " has no deploy access, or its engine did not answer."
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return name + " did not answer in time."
	}
	return "The call to " + name + " failed: " + safeError(err) + "."
}
