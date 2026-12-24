package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/auth"
)

type tokenSettingsData struct {
	pageData
	BrowserSession bool
	Tokens         []tokenRow
	// Unreadable says people.json cannot be used, so whether there are tokens is
	// unknown.
	Unreadable  bool
	Secret      string // a token just made, shown this once
	SecretName  string
	Error, Done string
	// Holders is set for an owner where others have tokens. CanMake is whether
	// this session may make one now, and Password whether it must give one.
	Holders, CanMake, Password bool
	// Stacks are those a token for an agent can be for.
	Stacks []tokenStack
}

type tokenRow struct {
	ID, Name, Role, Ends, Whose string
	Scope                       string // of a token for an agent
	Expired                     bool
}

// tokenLives are the end dates a new token is offered, in days.
var tokenLives = map[string]int{"30": 30, "90": 90, "365": 365}

func (h *Handler) tokenPage(w http.ResponseWriter, r *http.Request, status int, data *tokenSettingsData) {
	data.pageData = pageData{Page: "settings"}
	data.BrowserSession = auth.CookieAuthenticated(r)
	if data.BrowserSession {
		tokens, err := h.auth.Tokens(r)
		data.Unreadable = err != nil
		for _, t := range tokens {
			whose := t.Person
			if whose == "" {
				whose = "local owner"
			} else if auth.RoleOf(r) == auth.RoleOwner {
				data.Holders = true
			}
			data.Tokens = append(data.Tokens, tokenRow{ID: t.ID, Name: t.Name, Role: tokenRole(t), Scope: tokenScope(t.Proposal), Ends: t.Expires.UTC().Format("2 Jan 2006"), Expired: t.Expired, Whose: whose})
		}
		person, fresh := h.auth.Person(r) != "", h.auth.FreshSignIn(r)
		// Someone without the owner password signs in again instead.
		data.Password = !person || (!fresh && auth.RoleOf(r) == auth.RoleOwner)
		data.CanMake = !person || fresh || data.Password
		if data.CanMake && auth.RoleOf(r) == auth.RoleOwner {
			data.Stacks = h.tokenStacks()
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, r, "settings/tokens.html", data)
}

func (h *Handler) settingsTokens(w http.ResponseWriter, r *http.Request) {
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{})
}

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	role, _ := auth.ParseRole(r.PostFormValue("role"))
	days := tokenLives[r.PostFormValue("days")]
	life := time.Duration(days) * 24 * time.Hour
	var secret string
	var err error
	if r.PostFormValue("role") == "propose" {
		secret, err = h.createAgentToken(r, name, life)
	} else {
		secret, err = h.auth.CreateToken(r, r.PostFormValue("password"), name, role, life)
	}
	if err != nil {
		h.tokenPage(w, r, tokenStatus(err), &tokenSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{Secret: secret, SecretName: name})
}

func (h *Handler) revokeToken(w http.ResponseWriter, r *http.Request) {
	if err := h.auth.RevokeToken(r, r.PostFormValue("id")); err != nil {
		h.tokenPage(w, r, tokenStatus(err), &tokenSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{Done: "Token revoked."})
}

func tokenStatus(err error) int {
	switch {
	case errors.Is(err, auth.ErrCredentialSession), errors.Is(err, auth.ErrCredentialPassword), errors.Is(err, auth.ErrSignInAgain):
		return http.StatusForbidden
	case errors.Is(err, auth.ErrTokenInput), errors.Is(err, auth.ErrProposal), errors.Is(err, auth.ErrTokenLimit):
		return http.StatusBadRequest
	case errors.Is(err, auth.ErrTokenNotFound):
		return http.StatusNotFound
	case errors.Is(err, auth.ErrCredentialRate), errors.Is(err, auth.ErrCredentialBusy):
		return http.StatusTooManyRequests
	}
	return http.StatusServiceUnavailable
}
