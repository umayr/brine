package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// What a stack brought in from a running app starts with. The owner's choice is
// kept in one file; the review shows it and can change it for its own stacks.

type bringStart struct {
	AutoRollback bool `json:"auto_rollback"`
	// Rule is nil for no updates by themselves.
	Rule *updateRuleForm `json:"update_rule,omitempty"`
}

func (s bringStart) valid() bool {
	if s.Rule == nil {
		return true
	}
	_, ok := webhooks.NormalRule(ruleTrigger(*s.Rule))
	return ok
}

// bringStartView is the settings as the review and Settings show them.
type bringStartView struct {
	bringStart
	// DefaultWait is how many days a rule waits that does not say.
	DefaultWait int
	// RuleOff says why there can be no rule.
	RuleOff string
	// Unreadable says that the saved choice is not known.
	Unreadable bool
}

// Form is the rule, or what to offer for one.
func (v bringStartView) Form() updateRuleForm {
	if v.Rule != nil {
		return *v.Rule
	}
	return firstRule()
}

// bringStartView reads the choice. Without one, or when it cannot be read, a
// stack starts as any new one does and nothing updates by itself.
func (h *bringPages) bringStartView() bringStartView {
	v := bringStartView{bringStart: bringStart{AutoRollback: true}, DefaultWait: h.Deploys.WaitDays(nil)}
	if h.Webhooks == nil {
		v.RuleOff = h.noWebhooks()
	}
	data, err := os.ReadFile(h.startFile)
	if errors.Is(err, fs.ErrNotExist) {
		return v
	}
	var saved bringStart
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil || !saved.valid() {
		v.Unreadable = true
		return v
	}
	v.bringStart = saved
	if v.RuleOff != "" {
		v.Rule = nil
	}
	return v
}

func (h *bringPages) saveBringStart(s bringStart) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return ownerfile.Replace(h.startFile, data)
}

// bringStartForm reads the settings of a form that has them.
func bringStartForm(r *http.Request) bringStart {
	s := bringStart{AutoRollback: r.PostForm.Get("auto_rollback") == "on"}
	if r.PostForm.Get("rule") == "on" {
		f := readRuleForm(r.PostForm)
		s.Rule = &f
	}
	return s
}

func (h *bringPages) settingsBringStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to change this.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		h.renderAlert(w, "error", "The settings could not be read. Nothing was saved.")
		return
	}
	s := bringStartForm(r)
	if !s.valid() {
		h.renderAlert(w, "error", badRule+" Nothing was saved.")
		return
	}
	if err := h.saveBringStart(s); err != nil {
		log.Printf("settings of apps brought in: %v", err)
		h.renderAlert(w, "error", "The settings could not be saved.")
		return
	}
	h.renderAlert(w, "success", "Saved.")
}

// makeBrought saves a recipe with all of the app's variables as a stack, or
// nothing. problem beside a stack that was made is what is left to do by hand.
func (h *bringPages) makeBrought(r *http.Request, on string, app dill.App, recipe string, running dill.Running, start *bringStart) (made bool, problem string) {
	name := app.Name
	stack, err := h.Agent.Dill().Variables.CreateStack(r.Context(), storedHost(on), name, "compose.pkl",
		map[string]string{"compose.pkl": recipe}, running.Result.Values, h.variableAuthority(r, ""))
	if err != nil {
		return false, err.Error()
	}
	audit.NoteMade(r.Context(), stack.Host, name, stack.ID)
	defer h.Agent.Dill().LockStack(stack.ID)()
	if err := h.Stacks.RecordMaker(stack.ID, auth.By(r.Context())); err != nil {
		return false, sentence(err.Error()) + "."
	}
	// Without it the app is only offered again.
	if err := h.Stacks.SetBroughtFrom(stack.ID, store.ComposeApp{Project: app.Project, Services: app.Services}); err != nil {
		log.Printf("bring: what stack %s was brought in from is not saved: %v", stack.ID, err)
	}
	h.created(r, stack.ID)
	return true, h.startBrought(r, stack, start)
}

// startBrought gives a stack just made its settings, and returns what it could
// not.
func (h *bringPages) startBrought(r *http.Request, stack *store.Stack, start *bringStart) string {
	if start == nil {
		return ""
	}
	if h.Stacks.SetAutoRollback(stack.ID, start.AutoRollback) != nil {
		return "Automatic rollback and updates by themselves could not be set."
	}
	if start.Rule == nil {
		return ""
	}
	ctx, release, ok := h.Auth.SubmissionLease(r)
	if !ok || h.Webhooks == nil {
		return "It does not update by itself: the rule could not be set."
	}
	defer release()
	stack, err := h.Stacks.Get(stack.ID)
	if err != nil {
		return "It does not update by itself: the stack could not be read again."
	}
	if _, why := h.updates.saveUpdateRule(ctx, stack, *start.Rule); why != "" {
		return "It does not update by itself. " + why
	}
	return ""
}
