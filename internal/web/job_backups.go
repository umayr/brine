package web

// Stack → Backups: what backs the stack up (recipe_backup.go), and how to get it
// back. Brine knows only whether a run succeeded, and nothing of where or how a
// job keeps data.
// (Brine's backup of its own state is settings_backup.go.)

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// backupPages are the backups of the stacks and of Brine itself, and where they go.
type backupPages struct {
	*Handler
	mu       sync.Mutex
	outcomes map[string]stashedOutcome
}

func (h *backupPages) routes(r router) {
	r.Get("/web/stacks/{host}/{name}/backups", h.stackBackups)
	r.Post("/web/stacks/{host}/{name}/backups/run", h.runStackBackup)
	r.Post("/web/stacks/{host}/{name}/backups/job", h.chooseBackupJob)
	r.Post("/web/stacks/{host}/{name}/backups/destination", h.chooseDestination)
	r.Get("/api/stacks/{host}/{name}/backup", h.backupAPI)
	r.Post("/api/stacks/{host}/{name}/backup", h.backupAPI)
	r.short.Get("/settings/backup", h.settingsBackup)
	r.long.Post("/settings/backup/run", h.backupRun)
	r.long.Post("/settings/backup/destinations", h.destinationSave)
	r.long.Post("/settings/backup/destinations/delete", h.destinationDelete)
}

// backupTargets says which target what acts by itself on a stack is bound to.
type backupTargets interface {
	BackupTargetID(*store.Stack) string
}

// backupMetrics adds one stack's samples of what its recipe's schedules back it
// up with. A stack with no such backup has none.
func (h *backupPages) backupMetrics(e exposition, st *store.Stack, labels ...string) {
	runs := h.recipeRuns(context.Background(), st)
	if !runs.Any {
		return
	}
	e.flag("brine_stack_backup_readable", !runs.Unread, labels...)
	if runs.Unread {
		return
	}
	if !runs.Last.IsZero() {
		e.add("brine_stack_last_backup_info", 1, append(slices.Clone(labels), "result", runs.Result)...)
		e.add("brine_stack_last_backup_timestamp_seconds", runs.Last.Unix(), labels...)
	}
	if !runs.Success.IsZero() {
		e.add("brine_stack_last_backup_success_timestamp_seconds", runs.Success.Unix(), labels...)
	}
}

// ---------------------------------------------------------------- page

type backupPanel struct {
	Ref    string
	Stack  string
	Notice string
	Error  string
	recipeBackup
	// Hide is the menu of the stack's No backup, and Hidden the hiding of it,
	// where it is one that needs a person.
	Hide   *hideMenu
	Hidden *hiddenEntry
	// RestoreData and RestoreJob are the ways back that are told.
	RestoreData, RestoreJob bool
	// Destination is the owner's choice of where the recipe's blocks copy to.
	Destination *stackDestination
	may
}

// deployHost is the host whose records say what was deployed of the stack, also
// while deploys there are off.
func (h *backupPages) deployHost(stack *store.Stack) string {
	host, on := h.Deploys.Host(stack)
	if !on && host == "" {
		host = hostdeploy.LocalHost
	}
	return host
}

// savesData says that a service of the deployed stack has a snapshot block, as
// far as the deploy's record says: no host is asked.
func (h *backupPages) savesData(stack *store.Stack) bool {
	services, _, err := h.Deploys.Requests.SavedServices(stack.ID, h.deployHost(stack))
	return err == nil && len(services) > 0
}

// backupAccess admits a signed-in account, whose role the route already
// checked, and for a change only the browser
// session that passed the CSRF check, as schedules and jobs do.
func (h *backupPages) backupAccess(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return nil, false
	}
	if !auth.IsAccount(r) || (write && !auth.CookieAuthenticated(r)) {
		http.Error(w, "Only the owner, signed in with a browser session, can change this", http.StatusForbidden)
		return nil, false
	}
	stack, err := h.stackNamed(r)
	if err != nil {
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return nil, false
	}
	return stack, true
}

func (h *backupPages) renderBackups(w http.ResponseWriter, r *http.Request, stack *store.Stack, code int, notice, problem string) {
	p := backupPanel{may: mayOf(r), Stack: stack.Name, Ref: h.at(stack), Notice: notice, Error: problem}
	if p.CanOwn() {
		p.Destination = h.stackDestination(stack)
	}
	p.recipeBackup = h.readRecipeBackup(r.Context(), stack)
	p.Hide, p.Hidden = h.noBackupMessage(r, stack)
	p.RestoreData = h.savesData(stack)
	p.RestoreJob = !p.RestoreData || p.Chosen != ""
	// A routine's line is always named.
	p.Single = len(p.Lines) == 1 && !p.Lines[0].Routine
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Brine-Backups", "refused")
		w.WriteHeader(code)
	}
	h.render(w, "stack-backups", p)
}

func (h *backupPages) stackBackups(w http.ResponseWriter, r *http.Request) {
	if stack, ok := h.backupAccess(w, r, false); ok {
		h.renderBackups(w, r, stack, http.StatusOK, "", "")
	}
}

// noBackupMessage is the menu that hides the stack's No backup, or how it is
// hidden. Both are nil for a stack that needs no backup by what was read.
func (h *backupPages) noBackupMessage(r *http.Request, stack *store.Stack) (*hideMenu, *hiddenEntry) {
	snap := h.home.readAttention(r)
	of := func(i attentionItem) bool { return i.code == findings.StackNoBackup && i.about.StackID == stack.ID }
	if n := slices.IndexFunc(snap.Items, of); n >= 0 {
		menu := snap.Items[n].Hide
		if menu != nil {
			menu.ID, menu.Outline = "hide-backup", true
		}
		return menu, nil
	}
	if n := slices.IndexFunc(snap.Hidden, of); n >= 0 {
		return nil, &h.hiddenEntries(r, snap.Hidden[n:n+1])[0]
	}
	return nil, nil
}

func (h *backupPages) runStackBackup(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	if services := strings.Fields(r.PostFormValue("stop_anyway")); len(services) > 0 {
		r = r.WithContext(hostdeploy.AgreedAnyway(r.Context(), services))
	}
	started, code, problem := h.backUpByRecipe(r, stack)
	// The page watches the save, which a service may still say not now to.
	if id := started["request_id"]; id != "" {
		w.Header().Set("X-Brine-Save", id)
	}
	if problem != "" {
		if !strings.HasSuffix(problem, " Nothing was started.") && code != http.StatusBadGateway {
			problem += " Nothing was started."
		}
		h.renderBackups(w, r, stack, code, "", problem)
		return
	}
	h.renderBackups(w, r, stack, http.StatusOK, "Backup started.", "")
}

// ---------------------------------------------------------------- API

// backupAPI is GET and POST /api/stacks/{host}/{name}/backup: the stack's backup
// job, and "Back up now". The owner's session and token may use it, as they may
// run a job.
func (h *backupPages) backupAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.backupAccess(w, r, false)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		// A body that says it any other way agrees to nothing.
		var body struct {
			StopAnyway []string `json:"stop_anyway"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxHostForm)).Decode(&body) == nil && len(body.StopAnyway) > 0 {
			r = r.WithContext(hostdeploy.AgreedAnyway(r.Context(), body.StopAnyway))
		}
		started, code, problem := h.backUpByRecipe(r, stack)
		if problem != "" {
			if !strings.HasSuffix(problem, " Nothing was started.") && code != http.StatusBadGateway {
				problem += " Nothing was started."
			}
			hooksReply(w, code, map[string]string{"error": problem})
			return
		}
		hooksReply(w, code, started)
		return
	}
	// No restore is ever tested, so none is proven.
	hooksReply(w, http.StatusOK, map[string]any{"backup_job": stack.BackupJob, "restore_proven": false})
}
