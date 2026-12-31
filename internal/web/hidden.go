package web

// Messages of Needs attention that a person hides or puts off. internal/hidden
// keeps them; here they are taken from the pages, listed, hidden and shown.
// Nothing of what is alerted of, counted or blocked goes by them
// (hidden_forget.go forgets those whose thing is mended).

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hidden"
)

// hiddenPath is the one route that hides and shows.
const hiddenPath = "/web/attention/hidden"

// hideMenu is a Hide button with its choices.
type hideMenu struct {
	ID, Name string
	// Keys are the messages it hides, as the route takes them.
	Keys string
	// Outline is set where it stands on the page rather than in a notice.
	Outline bool
}

func hideMenuOf(id, name string, keys ...string) *hideMenu {
	return &hideMenu{ID: id, Name: name, Keys: strings.Join(keys, " ")}
}

// message is the item as it is hidden.
func (i attentionItem) message() hidden.Message {
	return hidden.Message{Identity: i.identity, Severity: findings.Severity(i.Sev), Occurrence: i.occurrence}
}

// own reports whether the item is of Brine itself, which only the owner hides.
func (i attentionItem) own() bool { return i.about.Stack == "" && i.about.Host == "" }

// mayHide reports whether whoever sent r may hide or show the item: signed in
// with a browser session, with a role that may act on its stack or host.
func (h *Handler) mayHide(r *http.Request, i attentionItem) bool {
	role := mayOf(r)
	switch {
	// The route that hides is closed to a held person.
	case h.Hidden == nil || !auth.CookieAuthenticated(r) || auth.Held(r.Context()) || i.code == findings.HiddenUnreadable || h.Hidden.Unreadable():
		return false
	case i.own():
		return role.CanOwn()
	}
	return role.CanRun()
}

// hides marks the item with what hides it now, and reports whether anything does.
func (h *Handler) hides(i *attentionItem, now time.Time) bool {
	i.records = h.Hidden.Covering(i.message(), now)
	return len(i.records) > 0
}

// record is the one that says until when the item is hidden: the longest.
func (i attentionItem) record() hidden.Record {
	return slices.MaxFunc(i.records, func(a, b hidden.Record) int {
		if a.Until.IsZero() || b.Until.IsZero() {
			return cmp.Compare(b.Until.Unix(), a.Until.Unix())
		}
		return a.Until.Compare(b.Until)
	})
}

// zone is Brine's time zone, or UTC and why where it cannot be read.
func (h *Handler) zone() (*time.Location, error) {
	name, _, err := h.Deploys.TimeZone()
	if err == nil {
		var zone *time.Location
		if zone, err = time.LoadLocation(name); err == nil {
			return zone, nil
		}
	}
	return time.UTC, err
}

// untilWords are when a hidden message comes back: "until 10:30".
func untilWords(until, now time.Time, zone *time.Location) string {
	if until.IsZero() {
		return ""
	}
	until, now = until.In(zone), now.In(zone)
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch day(until) {
	case day(now):
		return "until " + until.Format("15:04")
	case day(now.AddDate(0, 0, 1)):
		return "until tomorrow " + until.Format("15:04")
	}
	return "until " + until.Format("2 Jan 15:04")
}

// The choices of Hide, and Show.
const (
	hideHour     = "hour"
	hideTomorrow = "tomorrow"
	hideWeek     = "week"
	hideKeep     = "keep"
	hideShow     = "show"
)

// reminderHour is the hour, in Brine's time zone, at which a reminder of a day
// or a week comes.
const reminderHour = 8

// hideUntil is when choice brings a message back, zero for never.
func (h *Handler) hideUntil(choice string, now time.Time) (time.Time, error) {
	days := 1
	switch choice {
	case hideKeep:
		return time.Time{}, nil
	case hideHour:
		return now.Add(time.Hour), nil
	case hideWeek:
		days = 7
	}
	zone, err := h.zone()
	if err != nil {
		return time.Time{}, err
	}
	y, m, d := now.In(zone).Date()
	return time.Date(y, m, d+days, reminderHour, 0, 0, 0, zone).UTC(), nil
}

// hiddenEntry is one hidden message as a list shows it.
type hiddenEntry struct {
	ID, Subject, On, Text, Why string
	// Until is "until …", or "" for one that stays hidden.
	Until, By string
	At        time.Time
	// IDs are what Show takes, and CanShow whether whoever looks may press it.
	IDs     string
	CanShow bool
	until   time.Time
}

// hiddenEntries are the items that are hidden, the first to come back first.
func (h *Handler) hiddenEntries(r *http.Request, items []attentionItem) []hiddenEntry {
	if len(items) == 0 {
		return nil
	}
	zone, _ := h.zone()
	now := time.Now()
	out := make([]hiddenEntry, 0, len(items))
	for _, item := range items {
		record := item.record()
		var ids []string
		for _, one := range item.records {
			ids = append(ids, one.ID)
		}
		out = append(out, hiddenEntry{ID: "hidden-" + item.message().ID(), Subject: item.Title, On: item.On(), Text: item.Kind, Why: item.Reason,
			Until: untilWords(record.Until, now, zone), By: personName(record.By), At: record.At, IDs: strings.Join(ids, " "), CanShow: h.mayHide(r, item), until: record.Until})
	}
	slices.SortStableFunc(out, func(a, b hiddenEntry) int {
		if a.until.IsZero() != b.until.IsZero() {
			if a.until.IsZero() {
				return 1
			}
			return -1
		}
		return a.until.Compare(b.until)
	})
	return out
}

// stackHidden is the quiet lines of a stack's page: what of it is hidden.
func (h *homePages) stackHidden(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	at := r.URL.Query().Get("stack")
	var of []attentionItem
	for _, item := range h.readAttention(r).Hidden {
		if string(item.about.StackID) == at && at != "" {
			of = append(of, item)
		}
	}
	entries := h.hiddenEntries(r, of)
	for i := range entries {
		// No heading says it there.
		entries[i].Until = cmp.Or(entries[i].Until, "hidden")
	}
	h.render(w, "hidden-list", entries)
}

// maxHiddenAtOnce bounds what one request names.
const maxHiddenAtOnce = 200

// changeHidden hides messages or shows them again. The page names them; what is
// kept is Brine's own reading of each, so a name that fits nothing now is
// refused.
func (h *homePages) changeHidden(w http.ResponseWriter, r *http.Request) {
	release, ok := h.credentialForm(w, r, "Sign in with a browser session to hide messages")
	if !ok {
		return
	}
	defer release()
	refuse := func(code int, why string) { http.Error(w, why, code) }
	choice := r.PostForm.Get("for")
	names := r.PostForm["key"]
	if choice == hideShow {
		names = r.PostForm["id"]
	}
	if !slices.Contains([]string{hideHour, hideTomorrow, hideWeek, hideKeep, hideShow}, choice) || len(names) == 0 || len(names) > maxHiddenAtOnce {
		refuse(http.StatusBadRequest, "The request could not be read.")
		return
	}
	if h.Hidden == nil || h.Hidden.Unreadable() {
		refuse(http.StatusServiceUnavailable, capitalize(hidden.ErrUnreadable.Error())+".")
		return
	}
	snap := h.readAttention(r)
	audit.NoteOption(r.Context(), choice)
	if choice == hideShow {
		h.show(w, r, snap, names)
		return
	}

	shown := map[string]attentionItem{}
	for _, item := range slices.Concat(snap.Items, snap.Others) {
		shown[item.message().Key()] = item
	}
	var messages []hidden.Message
	var first attentionItem
	for i, key := range names {
		item, ok := shown[key]
		switch {
		case !ok:
			refuse(http.StatusConflict, "That message has changed or is gone, so nothing was hidden.")
			return
		case !h.mayHide(r, item):
			refuse(http.StatusForbidden, "Your role cannot hide this message.")
			return
		case i == 0:
			first = item
		}
		messages = append(messages, item.message())
	}
	now := time.Now().UTC()
	until, err := h.hideUntil(choice, now)
	if err != nil {
		refuse(http.StatusServiceUnavailable, "Brine's time zone cannot be read, so nothing was hidden.")
		return
	}
	noteHidden(r, first, len(messages))
	ids, err := h.Hidden.Hide(messages, auth.By(r.Context()), until, now)
	switch {
	case errors.Is(err, hidden.ErrFull):
		refuse(http.StatusConflict, capitalize(err.Error())+".")
	case err != nil:
		refuse(http.StatusServiceUnavailable, capitalize(err.Error())+".")
	default:
		zone, _ := h.zone()
		says := strings.TrimSpace("Hidden " + untilWords(until, now, zone))
		hooksReply(w, http.StatusOK, map[string]any{"ids": ids, "says": says})
	}
}

// noteHidden names in the audit log what was hidden or shown: whose it is and
// of which kind, never its reason.
func noteHidden(r *http.Request, first attentionItem, n int) {
	object := string(first.code) + " " + cmp.Or(first.about.Stack, first.about.HostName, first.about.Host, first.about.Name)
	if n > 1 {
		object = strconv.Itoa(n) + " messages"
	}
	audit.NoteObject(r.Context(), object)
}

// show forgets what hides the messages that the records with these IDs hide.
func (h *homePages) show(w http.ResponseWriter, r *http.Request, snap attentionSnapshot, names []string) {
	var ids []string
	var first attentionItem
	n := 0
	for _, item := range snap.Hidden {
		if !slices.ContainsFunc(item.records, func(one hidden.Record) bool { return slices.Contains(names, one.ID) }) {
			continue
		}
		if !h.mayHide(r, item) {
			http.Error(w, "Your role cannot show this message.", http.StatusForbidden)
			return
		}
		for _, one := range item.records {
			ids = append(ids, one.ID)
		}
		if n == 0 {
			first = item
		}
		n++
	}
	if n == 0 {
		http.Error(w, "That message is not hidden any more.", http.StatusConflict)
		return
	}
	noteHidden(r, first, n)
	if err := h.Hidden.Show(ids); err != nil {
		http.Error(w, capitalize(err.Error())+".", http.StatusServiceUnavailable)
		return
	}
	hooksReply(w, http.StatusOK, map[string]any{"says": "Shown"})
}
