package agents

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
)

// maxBody is more than the largest draft takes as JSON with each byte escaped.
const maxBody = 4 << 20

// Server is the HTTP side: the REST routes and the MCP server.
type Server struct {
	*Service
	Settings SettingsStore
	// Address is where people open Brine, or empty when it was not told.
	Address string
	Version func() string
}

// Mount registers every route. They are always there; the MCP server answers
// 404 while it is off.
func (s *Server) Mount(r chi.Router) {
	r.Post("/mcp", s.mcp)
	r.Get("/mcp", s.mcp)
	r.Delete("/mcp", s.mcp)

	r.Get("/api/agent/attention", s.rest(ToolNeedsAttention, 200, func(r *http.Request, p auth.Proposer) (any, error) { return s.NeedsAttention(r.Context(), p) }))
	r.Get("/api/agent/stacks", s.rest(ToolListStacks, 200, func(r *http.Request, p auth.Proposer) (any, error) { return s.Stacklist(p) }))
	r.Get("/api/agent/stacks/{host}/{name}", s.rest(ToolReadStack, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		return s.ReadStack(r.Context(), p, chi.URLParam(r, "host"), chi.URLParam(r, "name"))
	}))
	r.Get("/api/agent/stacks/{host}/{name}/logs", s.rest(ToolReadLogs, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		lines := DefaultLogLines
		if asked := r.URL.Query().Get("lines"); asked != "" {
			var err error
			if lines, err = strconv.Atoi(asked); err != nil {
				return nil, errLines
			}
		}
		return s.ReadLogs(r.Context(), p, chi.URLParam(r, "host"), chi.URLParam(r, "name"), r.URL.Query().Get("container"), lines)
	}))
	r.Post("/api/agent/check", s.rest(ToolCheckDraft, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		in, err := input(r)
		if err != nil {
			return nil, err
		}
		return s.Check(r.Context(), p, in)
	}))
	r.Get("/api/agent/drafts", s.rest(callListDrafts, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		all, err := s.ListDrafts(p)
		return map[string]any{"drafts": all}, err
	}))
	r.Post("/api/agent/drafts", s.rest(ToolSaveDraft, 201, func(r *http.Request, p auth.Proposer) (any, error) {
		in, err := input(r)
		if err != nil {
			return nil, err
		}
		return s.SaveDraft(r.Context(), p, "", in, s.Address)
	}))
	r.Get("/api/agent/drafts/{id}", s.rest(callReadDraft, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		return s.ReadDraft(r.Context(), p, chi.URLParam(r, "id"))
	}))
	r.Put("/api/agent/drafts/{id}", s.rest(ToolSaveDraft, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		in, err := input(r)
		if err != nil {
			return nil, err
		}
		return s.SaveDraft(r.Context(), p, chi.URLParam(r, "id"), in, s.Address)
	}))
	r.Delete("/api/agent/drafts/{id}", s.rest(callDiscardDraft, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		return map[string]bool{"discarded": true}, s.DiscardDraft(r.Context(), p, chi.URLParam(r, "id"))
	}))
	r.Post("/api/agent/drafts/{id}/plan", s.rest(ToolPlanDraft, 200, func(r *http.Request, p auth.Proposer) (any, error) {
		return s.Plan(r.Context(), p, chi.URLParam(r, "id"), s.Address)
	}))
}

// rest serves one call. Authentication lets only a token that proposes in; it
// is asked for again here, so that a route which is missing there gives nothing.
func (s *Server) rest(name string, status int, call func(*http.Request, auth.Proposer) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		audit.NoteObject(r.Context(), name)
		if name != ToolSaveDraft && name != callDiscardDraft {
			audit.Repeats(r.Context())
		}
		p, ok := auth.ProposerOf(r.Context())
		if !ok {
			writeProblem(w, &Problem{403, "only a token for proposing changes can be used here"})
			return
		}
		if err := s.limits.call(p.TokenID); err != nil {
			writeProblem(w, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		out, err := call(r, p)
		if err != nil {
			writeProblem(w, err)
			return
		}
		writeJSON(w, status, out)
	}
}

func input(r *http.Request) (in Input, err error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return in, errBody
	}
	return in, decode(data, &in)
}

// problem is what err may say to an agent.
func problem(err error) *Problem {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p
	}
	return errUnavailable
}

func writeProblem(w http.ResponseWriter, err error) {
	p := problem(err)
	if p.Status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "5")
	}
	writeJSON(w, p.Status, map[string]string{"error": p.Why})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
}
