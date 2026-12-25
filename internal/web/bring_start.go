package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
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
	// RuleOff says why no rule can be set.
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

// SetBringStart is startup-only: keeps the choice in the file at path.
func (h *Handler) SetBringStart(path string) { h.bringStartFile = path }

// bringStartView reads the choice. Without one, or when it cannot be read, a
// stack starts as any new one does and nothing updates by itself.
func (h *Handler) bringStartView() bringStartView {
	v := bringStartView{bringStart: bringStart{AutoRollback: true}, DefaultWait: h.waitDays(nil)}
	if h.webhooks == nil {
		v.RuleOff = "Updates by themselves need webhooks to be enabled in the server configuration."
	}
	data, err := os.ReadFile(h.bringStartFile)
	if h.bringStartFile == "" || errors.Is(err, fs.ErrNotExist) {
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

func (h *Handler) saveBringStart(s bringStart) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(h.bringStartFile), ".brought-in-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), h.bringStartFile)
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

func (h *Handler) settingsBringStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsOwner(r) || !auth.CookieAuthenticated(r) {
		http.Error(w, "Sign in with a browser session to change this.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if h.bringStartFile == "" || r.ParseForm() != nil {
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
func (h *Handler) makeBrought(r *http.Request, on, name, recipe string, running dill.Running, start *bringStart) (made bool, problem string) {
	if h.variableModeDisabled() || h.agent.Dill().Variables == nil {
		return false, "Variables are unavailable."
	}
	unlock, err := h.lockStack(r.Context(), name)
	if err != nil {
		return false, "Another request holds this stack, or this one was cancelled."
	}
	defer unlock()
	stack, err := h.agent.Dill().Variables.CreateStack(r.Context(), name, "compose.pkl",
		map[string]string{"compose.pkl": recipe}, running.Result.Values, h.variableAuthority(r))
	if err != nil {
		return false, err.Error()
	}
	return true, h.startBrought(r, on, stack, start)
}

// startBrought gives a stack just made its target, its maker and its settings,
// and returns what it could not.
func (h *Handler) startBrought(r *http.Request, on string, stack *store.Stack, start *bringStart) string {
	if on != "" {
		if err := h.store.SetHost(stack.Name, on); err != nil {
			return "Its target could not be set. Set it under Details before you plan."
		}
	}
	if err := h.store.RecordChange(stack.Name, auth.By(r.Context())); err != nil {
		return "Who made it could not be saved."
	}
	if start == nil {
		return ""
	}
	if h.store.SetAutoRollback(stack.Name, start.AutoRollback) != nil {
		return "Automatic rollback and updates by themselves could not be set."
	}
	if start.Rule == nil {
		return ""
	}
	ctx, release, ok := h.auth.SubmissionLease(r)
	if !ok || h.webhooks == nil {
		return "It does not update by itself: the rule could not be set."
	}
	defer release()
	stack, err := h.store.Get(stack.Name)
	if err != nil {
		return "It does not update by itself: the stack could not be read again."
	}
	if _, why := h.saveUpdateRule(ctx, stack, *start.Rule); why != "" {
		return "It does not update by itself. " + why
	}
	return ""
}
