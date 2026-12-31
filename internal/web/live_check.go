package web

import (
	"cmp"
	"encoding/json"
	"net/http"
	"path/filepath"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

type liveProblem struct {
	File    string `json:"file,omitempty"` // empty for the file in the editor
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

type liveAnswer struct {
	Verdict  dill.Verdict  `json:"verdict"`
	Message  string        `json:"message,omitempty"`
	Problems []liveProblem `json:"problems,omitempty"`
	Took     int64         `json:"took,omitempty"` // milliseconds of Dill's work
}

// stackLiveCheck answers the check the editor makes by itself while the
// entrypoint is being written. It comes on Validate's route, behind the same
// checks. The caller holds the stack's lock; release lets it go once the files
// are copied.
func (h *editorPages) stackLiveCheck(w http.ResponseWriter, r *http.Request, stack *store.Stack, release func()) {
	if h.readOnly(stack) {
		http.Error(w, "This stack is read-only", http.StatusForbidden)
		return
	}
	entrypoint := filepath.Base(stack.PklPath)
	content, submitted := r.PostForm["pkl_content"]
	if active := r.PostFormValue("active_file"); !submitted || active != "" && active != entrypoint {
		http.Error(w, "Only a draft of the stack's entrypoint is checked while typing", http.StatusUnprocessableEntity)
		return
	}
	copied, err := h.repositories.draftCopy(r.Context(), stack, entrypoint)
	release()
	// One entry for every pause in typing would bury the log. A check changes
	// nothing; refusals are still recorded, and so is the Validate button.
	audit.Quiet(r.Context())
	answer := liveAnswer{Verdict: dill.VerdictUnchecked}
	if err == nil {
		defer copied.Close()
		h.keepVisible(r.Context(), stack.ID, copied)
		var checked dill.Checked
		if checked, err = copied.CheckLive(r.Context(), content[0]); err == nil {
			answer.Verdict, answer.Message = checked.Verdict, checked.Message
			answer.Took = checked.Took.Milliseconds()
			for _, d := range checked.Diagnostics {
				problem := liveProblem{Line: d.Line, Message: d.Message}
				if d.File != entrypoint {
					problem.File = d.File
				}
				answer.Problems = append(answer.Problems, problem)
			}
			if checked.Verdict == dill.VerdictInvalid && len(answer.Problems) == 0 {
				answer.Problems = []liveProblem{{Message: firstLine(checked.Message)}}
			}
		}
	}
	if err != nil {
		_, held := hostdeploy.HeldReason(err)
		answer.Message = cmp.Or(held, err.Error())
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(answer)
}
