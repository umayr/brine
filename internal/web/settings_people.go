package web

import (
	"cmp"
	"errors"
	"net/http"

	"github.com/umayr/brine/internal/auth"
)

type peopleSettingsData struct {
	pageData
	BrowserSession bool
	Owner          string // the local owner's name
	// Address is --public-url; without it the steps show an example, which
	// the page replaces with its own origin. No header is read for it.
	Address string
	People  []personRow
	// Unreadable says people.json cannot be used, so who is listed is unknown.
	Unreadable bool
	// Groups says the provider's groups give the roles.
	Groups bool
	// Confirm is who is about to be made an owner and needs a password for it.
	Confirm     string
	ConfirmWho  personRow
	AnyWaiting  bool
	Error, Done string
}

type personRow struct {
	// Short is the handle as it is said elsewhere, without "sso:".
	Short        string
	Handle, Name string
	// Access is what they reach, in a few words, and Href their own page.
	Access, Href      string
	Subject, Email    string
	Verified          bool
	Disabled, Waiting bool
	SeenISO, Seen     string
}

// Called is the name a person goes by, or the handle where they gave none.
func (p personRow) Called() string { return cmp.Or(p.Name, p.Short) }

func (h *accountPages) personRow(p auth.Person, targets accessTargets) personRow {
	return personRow{
		Handle: p.Handle, Short: personName(p.Handle), Name: p.Name, Subject: p.Subject, Email: p.Email, Verified: p.Verified, Disabled: p.Disabled,
		Access: targets.words(p), Href: personHref(p.Handle), Waiting: p.Role == 0 && len(p.Lines) == 0 && !p.Disabled,
		SeenISO: p.Seen.UTC().Format("2006-01-02T15:04:05Z07:00"), Seen: p.Seen.UTC().Format("2006-01-02 15:04:05 UTC"),
	}
}

func (h *accountPages) peoplePage(w http.ResponseWriter, r *http.Request, status int, data *peopleSettingsData) {
	data.pageData = h.head(r, "settings")
	data.BrowserSession = auth.CookieAuthenticated(r)
	if data.BrowserSession {
		data.Address = h.Auth.PublicURL()
		data.Owner, data.Groups = h.Auth.OwnerName(), h.Auth.ProviderGroups()
		var people []auth.Person
		if h.Auth.OIDCEnabled() {
			var err error
			people, err = h.Auth.People()
			data.Unreadable = err != nil
		}
		targets, err := h.accessTargets(r.Context())
		if err != nil {
			data.Error = cmp.Or(data.Error, "The stacks cannot be read, so who reaches how many is not known.")
		}
		for _, p := range people {
			row := h.personRow(p, targets)
			if row.Handle == data.Confirm && row.Subject == r.PostFormValue("subject") {
				data.ConfirmWho = row
			}
			data.AnyWaiting = data.AnyWaiting || row.Waiting
			data.People = append(data.People, row)
		}
		if data.Confirm != "" && data.ConfirmWho.Handle == "" {
			data.Confirm, data.Error, status = "", sentence(auth.ErrPersonNotFound.Error())+".", http.StatusNotFound
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	h.render(w, "settings/people.html", data)
}

func (h *accountPages) settingsPeople(w http.ResponseWriter, r *http.Request) {
	h.peoplePage(w, r, http.StatusOK, &peopleSettingsData{})
}

func (h *accountPages) changePerson(action auth.PersonAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { h.applyToPerson(w, r, action) }
}

func (h *accountPages) applyToPerson(w http.ResponseWriter, r *http.Request, action auth.PersonAction) {
	handle, password := r.PostFormValue("handle"), r.PostFormValue("password")
	role, _ := auth.ParseRole(r.PostFormValue("role"))
	err := h.Auth.ChangePerson(r, handle, action, role, password)
	switch {
	case err == nil:
		h.peoplePage(w, r, http.StatusOK, &peopleSettingsData{Done: "Saved."})
	case password == "" && (errors.Is(err, auth.ErrCredentialPassword) || errors.Is(err, auth.ErrSignInAgain)):
		h.peoplePage(w, r, http.StatusForbidden, &peopleSettingsData{Confirm: handle})
	default:
		data := &peopleSettingsData{Error: sentence(err.Error()) + "."}
		status := tokenStatus(err)
		switch {
		case errors.Is(err, auth.ErrPersonNotFound):
			status = http.StatusNotFound
		case errors.Is(err, auth.ErrPersonRole), errors.Is(err, auth.ErrRoleFromProvider):
			status = http.StatusBadRequest
		case errors.Is(err, auth.ErrCredentialPassword):
			data.Confirm = handle
		}
		h.peoplePage(w, r, status, data)
	}
}
