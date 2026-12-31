package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
)

// accountPages are the people, tokens and agents that may use Brine, and what
// agents and people proposed.
type accountPages struct{ *Handler }

func (h *accountPages) routes(r router) {
	r.short.Get("/settings/tokens", h.settingsTokens)
	r.short.Post("/settings/tokens", h.createToken)
	r.short.Post("/settings/tokens/revoke", h.revokeToken)
	r.short.Post("/settings/tokens/days", h.saveTokenDays)
	r.Get("/settings/agents", h.settingsAgents)
	r.Post("/settings/agents", h.saveAgents)
	r.Get("/drafts/{id}", h.draftPage)
	r.Post("/drafts/{id}/review", h.draftFindings)
	r.Post("/drafts/{id}/accept", h.draftAccept)
	r.Post("/drafts/{id}/discard", h.draftDiscard)
	r.short.Post("/web/stacks/{host}/{name}/propose", h.propose)
	r.Post("/web/stacks/{host}/{name}/propose/check", h.proposeCheck)
	r.short.Post("/web/stacks/{host}/{name}/propose/withdraw", h.proposeWithdraw)
	r.short.Get("/settings/people", h.settingsPeople)
	if !h.Auth.OIDCEnabled() {
		return
	}
	// One route each, so that the audit log names what was done.
	r.short.Get(personPath, h.settingsPerson)
	r.short.Post(personPath, h.changeAccess)
	r.short.Post("/settings/people/role", h.changePerson(auth.GiveRole))
	r.short.Post("/settings/people/disable", h.changePerson(auth.DisablePerson))
	r.short.Post("/settings/people/enable", h.changePerson(auth.EnablePerson))
	r.short.Post("/settings/people/remove", h.changePerson(auth.RemoveWaiting))
	r.short.Post("/settings/people/remove-waiting", h.changePerson(auth.RemoveAllWaiting))
}

type tokenSettingsData struct {
	pageData
	BrowserSession bool
	Tokens         []tokenRow
	// Unreadable says people.json cannot be used, so whether there are tokens is
	// unknown.
	Unreadable bool
	// LimitedUnreadable says the same of the limited tokens.
	LimitedUnreadable bool
	Secret            string // a token just made, shown this once
	SecretName        string
	Error, Done       string
	// Holders is set for an owner where others have tokens. CanMake is whether
	// this session may make one now, and Password whether it must give one.
	Holders, CanMake, Password bool
	// Runs is whether a token of theirs may plan and deploy something.
	Runs bool
	// Stacks are those a limited token, or one for an agent, can be for.
	Stacks []tokenStack
	// Days is how long a new token is offered to last, and Limited whether one
	// is listed, whose last use is known.
	Days    int
	Limited bool
}

type tokenRow struct {
	ID, Name, Role, Whose string
	Ends                  time.Time
	Scope                 string // of a limited token, or one for an agent
	// UsedAt is a limited token's last use, and Used what stands for it
	// where there is none.
	UsedAt  *time.Time
	Used    string
	Expired bool
}

func (h *accountPages) tokenPage(w http.ResponseWriter, r *http.Request, status int, data *tokenSettingsData) {
	data.pageData = h.head(r, "settings")
	data.BrowserSession = auth.CookieAuthenticated(r)
	if data.BrowserSession {
		tokens, err := h.Auth.Tokens(r)
		data.Unreadable, data.LimitedUnreadable, data.Days = err != nil, h.Auth.LimitedUnreadable(), h.Auth.TokenDays()
		for _, t := range tokens {
			whose := t.Person
			if whose == "" {
				whose = "local owner"
			} else if auth.RoleOf(r) == auth.RoleOwner {
				data.Holders = true
			}
			row := tokenRow{ID: t.ID, Name: t.Name, Role: tokenRole(t), Scope: h.tokenScope(t), Ends: t.Expires, Expired: t.Expired, Whose: whose, Used: "not recorded"}
			if t.Limit != nil {
				data.Limited, row.Used = true, "never"
				if !t.Used.IsZero() {
					row.UsedAt = &t.Used
				}
			}
			data.Tokens = append(data.Tokens, row)
		}
		person, fresh := h.Auth.Person(r) != "", h.Auth.FreshSignIn(r)
		// Someone without the owner password signs in again instead.
		data.Runs = mayOf(r).CanRun() || auth.LinesDeploy(r.Context())
		data.Password = !person || (!fresh && auth.RoleOf(r) == auth.RoleOwner)
		data.CanMake = !person || fresh || data.Password
		if data.CanMake {
			data.Stacks = h.tokenStacks(r.Context())
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "settings/tokens.html", data)
}

func (h *accountPages) settingsTokens(w http.ResponseWriter, r *http.Request) {
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{})
}

func (h *accountPages) createToken(w http.ResponseWriter, r *http.Request) {
	name := r.PostFormValue("name")
	role, _ := auth.ParseRole(r.PostFormValue("role"))
	days, _ := strconv.Atoi(r.PostFormValue("days"))
	if days > 365 { // refused below, before it can overflow
		days = 0
	}
	life := time.Duration(days) * 24 * time.Hour
	var secret string
	var err error
	switch r.PostFormValue("role") {
	case "propose":
		secret, err = h.createAgentToken(r, name, life)
	case "limited":
		secret, err = h.createLimitedToken(r, name, life)
	default:
		secret, err = h.Auth.CreateToken(r, r.PostFormValue("password"), name, role, life)
	}
	if err != nil {
		h.tokenPage(w, r, tokenStatus(err), &tokenSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{Secret: secret, SecretName: name})
}

func (h *accountPages) createLimitedToken(r *http.Request, name string, life time.Duration) (string, error) {
	right, _ := auth.ParseRight(r.PostFormValue("right"))
	limit := auth.Limit{Right: right, All: r.PostFormValue("all_stacks") == "on"}
	if !limit.All {
		var ok bool
		if limit.Stacks, ok = h.boundStacks(r.PostForm["stack"]); !ok {
			return "", auth.ErrLimit
		}
	}
	return h.Auth.CreateLimitedToken(r, r.PostFormValue("password"), name, limit, life)
}

// boundStacks are the stacks at those "host/name" as they are now.
func (h *accountPages) boundStacks(refs []string) (out []auth.BoundStack, ok bool) {
	find := hosts.Finder(h.Stacks, h)
	for _, at := range refs {
		st, err := find(at)
		if err != nil {
			return nil, false
		}
		out = append(out, auth.BoundStack{ID: st.ID, Name: st.Name, Made: st.CreatedAt})
	}
	return out, true
}

func (h *accountPages) saveTokenDays(w http.ResponseWriter, r *http.Request) {
	if h.File.Tokens.EndAfter != nil {
		h.tokenPage(w, r, http.StatusConflict, &tokenSettingsData{Error: setByFile})
		return
	}
	days, _ := strconv.Atoi(r.PostFormValue("days"))
	if err := h.Auth.SetTokenDays(r, days); err != nil {
		h.tokenPage(w, r, tokenStatus(err), &tokenSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{Done: "Saved."})
}

func (h *accountPages) revokeToken(w http.ResponseWriter, r *http.Request) {
	if err := h.Auth.RevokeToken(r, r.PostFormValue("id")); err != nil {
		h.tokenPage(w, r, tokenStatus(err), &tokenSettingsData{Error: sentence(err.Error()) + "."})
		return
	}
	h.tokenPage(w, r, http.StatusOK, &tokenSettingsData{Done: "Token revoked."})
}

func tokenStatus(err error) int {
	switch {
	case errors.Is(err, auth.ErrCredentialSession), errors.Is(err, auth.ErrCredentialPassword), errors.Is(err, auth.ErrSignInAgain):
		return http.StatusForbidden
	case errors.Is(err, auth.ErrTokenInput), errors.Is(err, auth.ErrProposal), errors.Is(err, auth.ErrLimit), errors.Is(err, auth.ErrTokenDays), errors.Is(err, auth.ErrTokenLimit):
		return http.StatusBadRequest
	case errors.Is(err, auth.ErrTokenNotFound):
		return http.StatusNotFound
	case errors.Is(err, auth.ErrCredentialRate), errors.Is(err, auth.ErrCredentialBusy):
		return http.StatusTooManyRequests
	}
	return http.StatusServiceUnavailable
}
