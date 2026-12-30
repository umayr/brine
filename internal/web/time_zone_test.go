package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/jobclock"
)

// The time zone of the schedules is an owner's to set, and an empty one goes
// back to what counts without it.
func TestTimeZoneSetting(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	const at = "/settings/time-zone"
	zone := func() string {
		name, from, err := r.handler.Deploys.TimeZone()
		if err != nil {
			t.Fatal(err)
		}
		return name + " " + string(from)
	}
	was := zone()
	berlin := url.Values{"zone": {"Europe/Berlin"}}
	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": noCSRF} {
		if w := r.do("POST", at, headers, berlin); w.Code < 300 {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	for _, bad := range []string{"Berlin", "Local", "../etc/passwd", "<b>"} {
		if body := r.post(at, url.Values{"zone": {bad}}).Body.String(); !strings.Contains(body, "Nothing was changed") || strings.Contains(body, "<b>") {
			t.Errorf("%q: %s", bad, body)
		}
	}
	if got := zone(); got != was {
		t.Fatalf("a refused request saved %q", got)
	}
	if body := r.post(at, berlin).Body.String(); !strings.Contains(body, "Schedules use Europe/Berlin.") {
		t.Errorf("save: %s", body)
	}
	if got := zone(); got != "Europe/Berlin "+string(jobclock.FromSettings) {
		t.Errorf("saved %q", got)
	}
	page := func() string { return r.do("GET", "/settings/reliability", r.session, nil).Body.String() }
	if body := page(); !strings.Contains(body, `value="Europe/Berlin"`) {
		t.Errorf("page: %s", body)
	}
	if body := r.post(at, url.Values{"zone": {" "}}).Body.String(); !strings.Contains(body, "Saved.") || zone() != was {
		t.Errorf("clear: %q %s", zone(), body)
	}
	name, _, _ := strings.Cut(was, " ")
	if body := page(); !strings.Contains(body, `value="" placeholder="`+name+`"`) {
		t.Errorf("page without one: %s", body)
	}
}
