package web

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
)

type localAttemptHistoryRow struct {
	ID, Action, Actor, Source, ConfiguredEndpoint, InputsTag string
	Started, Returned, WorkspaceUpdated                      string
	Outcome                                                  string
	// DillOperation, DillOutcome and DillEffects are Dill's reported dill.operation/1
	// values, kept verbatim. They are empty for attempts that carry none.
	DillOperation, DillOutcome, DillEffects, DillSummary string
	// Tone (ok|err|unknown) and Label are the short form of Outcome for status lines and tables.
	Tone, Label string
}

func (h *Handler) localAttemptPage(w http.ResponseWriter, r *http.Request) {
	h.serveLocalAttempts(w, r, false)
}

func (h *Handler) localAttemptHistory(w http.ResponseWriter, r *http.Request) {
	h.serveLocalAttempts(w, r, true)
}

func (h *Handler) serveLocalAttempts(w http.ResponseWriter, r *http.Request, fragment bool) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	if h.localAttempts == nil || store.ValidateStackName(name) != nil {
		http.NotFound(w, r)
		return
	}
	if !auth.CookieAuthenticated(r) {
		http.Error(w, "Local attempt history requires a signed-in browser", http.StatusForbidden)
		return
	}
	r, release, ok := h.historySession(w, r, false)
	if !ok {
		return
	}
	defer release()
	// Read-only evidence must remain accessible if launch or source mutation is fenced.
	st, err := h.store.Get(name)
	if err != nil || st == nil || st.Name != name {
		http.NotFound(w, r)
		return
	}
	if !fragment {
		h.render(w, r, "stacks/attempts.html", &struct {
			pageData
			Stack string
		}{pageData: pageData{Page: "stacks"}, Stack: name})
		return
	}
	rows, unavailable := h.readLocalAttempts(st)
	if r.Context().Err() != nil {
		return
	}
	h.renderPartial(w, r, "local-attempt-history", struct {
		Stack       string
		Rows        []localAttemptHistoryRow
		Unavailable bool
	}{name, rows, unavailable})
}

func (h *Handler) readLocalAttempts(st *store.Stack) ([]localAttemptHistoryRow, bool) {
	rows, err := h.localAttempts.List(st.Name, st.CreatedAt)
	if err != nil {
		return nil, true
	}
	out := make([]localAttemptHistoryRow, 0, len(rows))
	for _, record := range rows {
		outcome, tone, label := "Unknown — inspect the original target before retrying", "unknown", "outcome unknown"
		switch record.State {
		case localattempts.ReturnedOK:
			outcome, tone, label = "Returned without an error", "ok", "returned"
		case localattempts.ReturnedError:
			outcome, tone, label = "Returned an error — effects may be partial", "err", "returned an error"
		}
		if op := record.Operation; op != nil {
			outcome = op.Summary(record.State)
		}
		source := "Workspace"
		if record.Input.Source == "git" {
			source = "Git"
		}
		row := localAttemptHistoryRow{
			ID: record.ID, Action: record.Input.Action, Actor: record.Input.Actor, Source: source,
			ConfiguredEndpoint: record.Input.TargetDigest, InputsTag: record.Input.InputsTag, Outcome: outcome, Tone: tone, Label: label,
			Started: record.StartedAt.Format(time.RFC3339Nano), WorkspaceUpdated: record.Input.SourceUpdatedAt.Format(time.RFC3339Nano),
		}
		if op := record.Operation; op != nil {
			row.DillOperation, row.DillOutcome, row.DillEffects, row.DillSummary = op.ID, op.Outcome, op.Effects, op.Summary(record.State)
		}
		if !record.FinishedAt.IsZero() {
			row.Returned = record.FinishedAt.Format(time.RFC3339Nano)
		}
		out = append(out, row)
	}
	return out, false
}
