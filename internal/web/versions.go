package web

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// versionPages show the kept versions of a workspace stack's files, restore one
// and clear the old ones.
type versionPages struct{ *Handler }

func (h *versionPages) routes(r router) {
	r.short.Get("/web/stacks/{host}/{name}/versions/{number}", h.versionChanges)
	r.short.Post("/web/stacks/{host}/{name}/versions/clear", h.clearVersions)
	r.short.Get("/stacks/{host}/{name}/restore", h.restoreReview)
	r.short.Post("/stacks/{host}/{name}/restore", h.restore)
}

// versionRow is a version in the History tab.
type versionRow struct {
	history.Version
	may
	Ref              string
	Stack            string
	Who              string // as the requests beside it name them
	Newest, Deployed bool
	First            bool // no version before it is kept
	Same             bool // the files are as in it now, so there is nothing to restore
}

// What says what made the version.
func (v versionRow) What() string {
	if v.First && v.How == history.Outside {
		return "As Brine first kept it"
	}
	return versionWords(v.Version)
}

func (v versionRow) Files() string {
	files := count(v.Changed, "file")
	if v.First {
		return files
	}
	return files + " changed"
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}

func versionWords(v history.Version) string {
	switch v.How {
	case history.Browser:
		return "Saved"
	case history.API:
		return "Saved through the API"
	case history.Agent:
		return "An agent's draft, accepted"
	case history.Proposed:
		return "A proposal, accepted"
	case history.UpdateRule:
		return "Changed by the update rule"
	case history.Restore:
		return "Version " + strconv.Itoa(v.From) + " restored"
	case history.Outside:
		return "Changed outside Brine"
	case history.Pushed:
		return "Pushed"
	}
	return string(v.How)
}

// versionList is a stack's versions, newest first, with what the History tab says
// above them. Clearable is set when there are old ones.
type versionList struct {
	Rows      []versionRow
	Notes     []string
	Clearable bool
}

// nameOf is personName with the local owner called by their username.
func (h *Handler) nameOf(who string) string {
	if who == auth.LocalOwner {
		return h.Auth.OwnerName()
	}
	return personName(who)
}

// versionsOf lists the versions of a workspace stack. running is the request that
// last may have changed what runs, and known whether that could be told.
func (h *versionPages) versionsOf(r *http.Request, stack *store.Stack, running *hostdeploy.Record, known bool) (out versionList) {
	versions, err := h.Versions.List(r.Context(), stack, 0, -1)
	if err != nil {
		out.Notes = []string{historyProblem(stack.Name, err)}
		return out
	}
	out.Clearable = len(versions) > 1
	for i, v := range versions {
		who := v.By
		if who != "" {
			who = h.nameOf(who)
		}
		if v.AcceptedBy != "" {
			who += ", accepted by " + h.nameOf(v.AcceptedBy)
		}
		out.Rows = append(out.Rows, versionRow{Version: v, may: mayOf(r), Stack: stack.Name, Ref: h.at(stack), Who: who, Newest: i == 0, First: i == len(versions)-1})
	}
	now, _, err := h.Versions.Now(stack)
	switch {
	case err != nil:
		note := "The files as they are now cannot be kept as a version: " + err.Error() + "."
		if _, _, missing, err := h.Versions.Left(stack); err == nil && len(missing) > 0 {
			note += " Restore puts it right."
		}
		out.Notes = append(out.Notes, note)
	case len(versions) == 0 || versions[0].Digest != now.Digest:
		out.Notes = append(out.Notes, "The files as they are now are not a version yet. The next save, plan or restore keeps them.")
	}
	for i := range out.Rows {
		out.Rows[i].Same = err == nil && out.Rows[i].Digest == now.Digest
	}
	if len(versions) == 0 || known && (running == nil || !hostdeploy.IsDeploy(running.ActionName())) {
		return out
	}
	if !known || !running.Succeeded() || running.FilesDigest == "" {
		out.Notes = append(out.Notes, "Which version is deployed is unknown.")
		return out
	}
	at := slices.IndexFunc(out.Rows, func(v versionRow) bool { return v.Digest == running.FilesDigest })
	if at < 0 {
		out.Notes = append(out.Notes, "The deployed files are none of these versions.")
		return out
	}
	out.Rows[at].Deployed = true
	return out
}

// historyProblem is what a page says when a stack's history is off or cannot be
// read. The log has the rest.
func historyProblem(stack string, err error) string {
	if errors.Is(err, history.ErrOff) {
		return "No versions of the files are kept: " + strings.TrimPrefix(err.Error(), history.ErrOff.Error()+": ") + "."
	}
	log.Printf("the history of %s: %v", stack, err)
	return "The versions of the files cannot be read, and none is added until they can. Saves and deploys still work."
}

// versionChanges is what a version changed, against the one before it or against
// the files as they are now.
func (h *versionPages) versionChanges(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	number, bad := strconv.Atoi(chi.URLParam(r, "number"))
	if err != nil || bad != nil || stack.Git != nil {
		http.Error(w, "Version not found", http.StatusNotFound)
		return
	}
	d := struct {
		Stack, Ref     string
		Number         int
		Now            bool
		Title, Problem string
		From, To       string // the entrypoints, where they differ
		Files          []sourceDiff
	}{Stack: name, Ref: addressed(r), Number: number, Now: r.URL.Query().Get("against") == "now"}
	v, files, err := h.Versions.Read(r.Context(), stack, number)
	if errors.Is(err, history.ErrNoVersion) {
		http.Error(w, "Version not found", http.StatusNotFound)
		return
	}
	from, to := history.Version{}, v
	var before, after map[string]history.File
	if err == nil && d.Now {
		d.Title = "From this version to the files as they are now"
		from, before = v, files
		if to, after, err = h.Versions.Now(stack); err != nil {
			d.Problem = "The files as they are now cannot be read: " + err.Error() + "."
		}
	} else if err == nil {
		after = files
		switch from, before, err = h.Versions.Read(r.Context(), stack, number-1); {
		case errors.Is(err, history.ErrNoVersion):
			d.Title, err = "The first version that is kept", nil
			from.Entrypoint = to.Entrypoint
		default:
			d.Title = "From version " + strconv.Itoa(number-1) + " to this one"
		}
	}
	if err != nil {
		d.Problem = cmp.Or(d.Problem, historyProblem(name, err))
	} else {
		d.Files = versionDiffs(before, after)
		if from.Entrypoint != to.Entrypoint {
			d.From, d.To = from.Entrypoint, to.Entrypoint
		}
	}
	h.render(w, "version-changes", d)
}

// versionDiffs is the line diff of the files that differ.
func versionDiffs(before, after map[string]history.File) []sourceDiff {
	contents := func(files map[string]history.File) map[string][]byte {
		out := map[string][]byte{}
		for name, f := range files {
			out[name] = f.Content
		}
		return out
	}
	return slices.DeleteFunc(diffSource(contents(before), contents(after), true), func(d sourceDiff) bool { return d.Change == "Unchanged" })
}

// ---------------------------------------------------------------- Restore

type restoreData struct {
	pageData
	Ref     string
	Stack   string
	Version versionRow
	// Refused is why there is nothing to restore, and Note what came of a restore
	// that was asked for.
	Refused, Note string
	// Outside is set when the files now are not a version yet.
	Outside bool
	// Missing names the recorded files that are not there now.
	Missing  []string
	Files    []sourceDiff
	From, To string // the entrypoints
	// Seen is of everything the page shows. A restore from it is refused once any of
	// that is another.
	Seen string

	files map[string]history.File
}

// restoreOf reads what restoring a version would change. The caller has the stack.
func (h *versionPages) restoreOf(ctx context.Context, stack *store.Stack, number int) (d restoreData, err error) {
	d.Stack, d.Ref = stack.Name, h.at(stack)
	v, files, err := h.Versions.Read(ctx, stack, number)
	if err != nil {
		return d, err
	}
	d.Version, d.files = versionRow{Version: v, Ref: d.Ref}, files
	newest, err := h.Versions.List(ctx, stack, 0, 1)
	if err != nil {
		return d, err
	}
	// Missing recorded files do not stand in the way: restoring is what puts
	// that right.
	now, before, missing, err := h.Versions.Left(stack)
	if err != nil {
		d.Refused = "The files as they are now cannot be kept, so nothing is restored over them: " + err.Error() + "."
		return d, nil
	}
	d.Missing = missing
	if now.Digest == v.Digest && len(missing) == 0 {
		d.Refused = "The files are already as they were in this version."
		return d, nil
	}
	d.Outside = len(newest) == 0 || newest[0].Digest != now.Digest
	d.Files, d.From, d.To = versionDiffs(before, files), now.Entrypoint, v.Entrypoint
	d.Seen = store.ContentHash(fmt.Appendf(nil, "%s %s %q", now.Digest, v.Digest, missing))
	return d, nil
}

// restoreStack is the workspace stack of a request to restore or clear, which only
// an owner's browser session makes. A stack from Git goes back in its repository.
func (h *versionPages) restoreStack(w http.ResponseWriter, r *http.Request) (*store.Stack, bool) {
	stack, ok := h.backups.backupAccess(w, r, true)
	if ok && stack.Git != nil {
		http.Error(w, "This stack's files come from Git. Go back in the repository instead.", http.StatusConflict)
		return nil, false
	}
	return stack, ok
}

func (h *versionPages) restoreReview(w http.ResponseWriter, r *http.Request) {
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.readStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	if stack, ok := h.restoreStack(w, r); ok {
		h.showRestore(w, r, stack, http.StatusOK, "")
	}
}

func (h *versionPages) showRestore(w http.ResponseWriter, r *http.Request, stack *store.Stack, status int, note string) {
	number, _ := strconv.Atoi(r.FormValue("version"))
	d, err := h.restoreOf(r.Context(), stack, number)
	switch {
	case errors.Is(err, history.ErrNoVersion):
		http.Error(w, "Version not found", http.StatusNotFound)
		return
	case err != nil:
		d.Refused = historyProblem(stack.Name, err)
		d.Version.Number = number
	}
	d.pageData, d.Note = h.head(r, "stacks").under(stackHref(h.at(stack))).showing(h.at(stack), stack.ID), note
	if status != http.StatusOK {
		audit.Failed(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "stacks/restore.html", d)
}

// restore writes the reviewed version's files over the stack's, and keeps both.
// It deploys nothing.
func (h *versionPages) restore(w http.ResponseWriter, r *http.Request) {
	// The session's lease comes before the stack, as for every source save.
	_, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, ok := h.restoreStack(w, r)
	if !ok {
		return
	}
	audit.NoteTarget(r.Context(), stack.Host, name, "")
	// What is begun is finished, also when the browser has left.
	ctx, cancel := httpx.Detached(r.Context(), time.Minute)
	defer cancel()
	number, _ := strconv.Atoi(r.PostForm.Get("version"))
	d, err := h.restoreOf(ctx, stack, number)
	if err != nil || d.Refused != "" || d.Seen != r.PostForm.Get("seen") {
		h.showRestore(w, r, stack, http.StatusConflict, "The files changed since you looked. Nothing was restored: review it again.")
		return
	}
	failed := func(note string, err error) {
		log.Printf("restore version %d of %s: %v", number, name, err)
		h.showRestore(w, r, stack, http.StatusInternalServerError, note)
	}
	// What follows writes before changing asks again.
	if !h.stillEdits(w, r, id) {
		return
	}
	now, left, missing, err := h.Versions.Left(stack)
	if err == nil {
		_, err = h.Versions.Keep(ctx, stack, history.Version{How: history.Outside, Entrypoint: now.Entrypoint}, left)
	}
	if err != nil {
		failed("The files as they are now could not be kept as a version, so nothing was restored.", err)
		return
	}
	// Keeping them waited for the history, so it is asked again.
	if !h.stillEdits(w, r, id) {
		return
	}
	// Of files of which some are missing there is no digest: whoever deploys
	// next is shown the plan.
	before := ""
	if len(missing) == 0 {
		before, err = h.Stacks.SourceDigest(id)
	}
	if err == nil {
		err = h.Stacks.MarkRestored(id, before)
	}
	if err != nil {
		failed("The restore could not be recorded, so nothing was restored.", err)
		return
	}
	made, ok := h.changing(w, r, id)
	if !ok {
		return
	}
	defer made()
	files := map[string]string{}
	for path, f := range d.files {
		files[path] = string(f.Content)
	}
	if err := h.Stacks.RestoreFiles(id, d.Version.Entrypoint, files); err != nil {
		note := "The files could not be written, so they are as they were: " + err.Error() + "."
		if errors.Is(err, store.ErrPartlyReplaced) {
			note = "Only some of the files were restored. Look at them before you plan. The version before has them all."
		}
		failed(note, err)
		return
	}
	// Again, so that a plan that read the files in between is not one of these.
	if err := h.Stacks.MarkRestored(id, before); err != nil {
		log.Printf("the restore of %s could not be recorded again after it: %v", name, err)
	}
	if stack, err = h.Stacks.Get(id); err == nil {
		_, err = h.Versions.KeepNow(ctx, stack, history.Version{By: auth.By(r.Context()), How: history.Restore, From: number})
	}
	if err != nil {
		// The tab says that the files are not a version yet.
		log.Printf("restored version %d of %s is not kept as a new one: %v", number, name, err)
	}
	http.Redirect(w, r, stackHref(addressed(r))+"?tab=history", http.StatusSeeOther)
}

// ---------------------------------------------------------------- Clear

// clearVersions deletes every version but the one the files are now.
func (h *versionPages) clearVersions(w http.ResponseWriter, r *http.Request) {
	_, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	name := chi.URLParam(r, "name")
	id, ok := h.alertStackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitStack(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, ok := h.restoreStack(w, r)
	if !ok {
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), time.Minute)
	defer cancel()
	_, err := h.Versions.KeepNow(ctx, stack, history.Version{How: history.Outside})
	if err == nil {
		err = h.Versions.Clear(ctx, stack)
	}
	if err != nil {
		log.Printf("clear the history of %s: %v", name, err)
		h.renderAlert(w, "error", "The history may not be cleared. Look at the list, then try again.")
		return
	}
	w.Header().Set("HX-Trigger", "load-history")
	h.renderAlert(w, "success", "History cleared")
}
