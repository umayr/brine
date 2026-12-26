package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/metricshistory"
)

// clearRequest is the body of a clear: a host ("" for every host) and an age
// in whole days. A GET carries the same two as query parameters.
type clearRequest struct {
	Host          string `json:"host"`
	OlderThanDays int    `json:"older_than_days"`
}

// clearReply is the answer to a clear. A preview counts what a clear would
// delete; a clear reports what it deleted, and any failure as an error.
type clearReply struct {
	Host          string     `json:"host"`
	OlderThanDays int        `json:"older_than_days"`
	Before        time.Time  `json:"before"`
	Samples       *int64     `json:"samples,omitempty"`
	From          *time.Time `json:"from,omitempty"`
	To            *time.Time `json:"to,omitempty"`
	Deleted       *int64     `json:"deleted,omitempty"`
	Error         string     `json:"error,omitempty"`
}

// metricsHistoryClear previews (GET) or clears (POST) the metrics history
// samples older than an age in days, for one host or every host. Only the owner
// may use it: an owner session or the owner's token. Bearer tokens need no CSRF
// token; a browser session is checked by the authentication middleware.
func (s *Server) metricsHistoryClear(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	reply := func(status int, body clearReply) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	if !auth.IsOwner(r) {
		reply(http.StatusForbidden, clearReply{Error: "Only the owner can clear metrics history"})
		return
	}
	if s.history == nil {
		reply(http.StatusNotFound, clearReply{Error: "Metrics history is off"})
		return
	}
	var req clearRequest
	if r.Method == http.MethodGet {
		req.Host = r.URL.Query().Get("host")
		days, err := strconv.Atoi(r.URL.Query().Get("older_than_days"))
		if err != nil {
			days = 0 // refused by Cutoff below
		}
		req.OlderThanDays = days
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		// Exactly these fields: a misspelt host must not read as every host.
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
			reply(http.StatusBadRequest, clearReply{Error: "Invalid clear request"})
			return
		}
	}
	before, err := metricshistory.Cutoff(r.Context(), s.history, req.Host, req.OlderThanDays, time.Now())
	if err != nil {
		if bad, ok := errors.AsType[metricshistory.BadScope](err); ok {
			reply(http.StatusBadRequest, clearReply{Error: bad.Error()})
			return
		}
		reply(http.StatusInternalServerError, clearReply{Error: "The metrics history cannot be read or cleared."})
		return
	}
	base := clearReply{Host: req.Host, OlderThanDays: req.OlderThanDays, Before: before}
	if r.Method == http.MethodGet {
		p, err := s.history.Preview(r.Context(), req.Host, before)
		if err != nil {
			reply(http.StatusInternalServerError, clearReply{Error: "The metrics history cannot be read or cleared."})
			return
		}
		base.Samples = &p.Samples
		if p.Samples > 0 {
			base.From, base.To = &p.From, &p.To
		}
		reply(http.StatusOK, base)
		return
	}
	object := "all hosts"
	if req.Host != "" {
		object = "host " + req.Host
	}
	audit.NoteObject(r.Context(), object)
	audit.NoteOption(r.Context(), fmt.Sprintf("older=%dd", req.OlderThanDays))
	n, err := s.history.Clear(r.Context(), req.Host, before)
	audit.NoteOption(r.Context(), fmt.Sprintf("deleted=%d", n))
	base.Deleted = &n
	if err != nil {
		base.Error = err.Error()
		reply(http.StatusInternalServerError, base)
		return
	}
	reply(http.StatusOK, base)
}
