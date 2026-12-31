package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// What is hidden is forgotten once it is read to be mended, and only then.
func TestWhatIsMendedIsForgotten(t *testing.T) {
	t.Parallel()
	h := newHandler(t, Deps{})
	web := &store.Stack{ID: "a", Name: "web"}
	running := engine.ContainerInfo{ID: "1", Name: "web-1", Stack: "web", State: "running", Status: "Up", WritesStorage: true}
	down := running
	down.State, down.Status = "exited", "Exited (1) 1 hour ago"

	// read is every source read, with nothing wrong.
	read := func() attentionInput {
		return attentionInput{Now: attentionNow, Facts: findings.Facts{
			StacksRead: findings.Done, Stacks: []*store.Stack{web}, ContainersRead: findings.Done, Containers: []engine.ContainerInfo{running},
			HostsRead: findings.Done, Hosts: []hosts.Host{{ID: "h1", Name: "nas", Connected: true}},
			// Its backup job has a schedule.
			JobRuns:     map[store.StackID]deploys.StackRuns{"a": {Answered: true, Current: true, JobScheduled: true}},
			Disks:       map[string]*findings.Disk{"local": {Used: 0.5}},
			DeploysRead: findings.Done, BackupsRead: findings.Done,
		}}
	}
	crash := hidden.Record{Identity: findings.Identity{Kind: findings.OfContainersKind, Stack: "a", Host: "local"}}
	away := hidden.Record{Identity: findings.Identity{Kind: findings.HostNotConnected, Host: "h1"}}
	disk := hidden.Record{Identity: findings.Identity{Kind: findings.DiskFull, Host: "local"}}
	deploy := hidden.Record{Identity: findings.Identity{Kind: findings.DeployFailed, Stack: "a", Host: "local"}}
	backup := hidden.Record{Identity: findings.Identity{Kind: findings.BackupFailed, Name: "Scheduled backup"}}
	none := hidden.Record{Identity: findings.Identity{Kind: findings.StackNoBackup, Stack: "a", Host: "local"}}

	for name, r := range map[string]hidden.Record{"crash": crash, "host away": away, "disk": disk, "deploy": deploy, "backup": backup, "no backup": none} {
		if !h.mendedBy(read())(r) {
			t.Errorf("%s: mended and kept", name)
		}
	}
	for name, c := range map[string]struct {
		r      hidden.Record
		change func(*attentionInput)
	}{
		"still down":           {crash, func(in *attentionInput) { in.Containers = []engine.ContainerInfo{down} }},
		"containers not read":  {crash, func(in *attentionInput) { in.ContainersRead = findings.Unread }},
		"containers failed":    {crash, func(in *attentionInput) { in.ContainersRead = findings.Failed }},
		"stacks failed":        {crash, func(in *attentionInput) { in.StacksRead = findings.Failed }},
		"hosts not read":       {away, func(in *attentionInput) { in.HostsRead, in.Hosts = findings.Unread, nil }},
		"disk not read":        {disk, func(in *attentionInput) { in.Disks = nil }},
		"disk nearly full":     {disk, func(in *attentionInput) { in.Disks["local"].Used = 0.89 }},
		"records failed":       {deploy, func(in *attentionInput) { in.DeploysRead = findings.Failed }},
		"no backup unjudged":   {none, func(in *attentionInput) { in.DeploysRead = findings.Unread }},
		"backups not asked":    {backup, func(in *attentionInput) { in.BackupsRead = findings.Unread }},
		"turned off":           {none, func(in *attentionInput) { in.Off = map[findings.Kind]bool{findings.StackNoBackup: true} }},
		"disk turned off":      {disk, func(in *attentionInput) { in.Off = map[findings.Kind]bool{findings.DiskFull: true} }},
		"a stack that is down": {none, func(in *attentionInput) { in.Containers = nil }},
		"a stack unreadable": {crash, func(in *attentionInput) {
			in.Stacks, in.Unreadable = nil, []store.UnreadableStack{{Name: "web"}}
		}},
		"a host's read failed": {hidden.Record{Identity: findings.Identity{Kind: findings.ContainersNotRead, Host: "h1"}}, func(in *attentionInput) {
			in.HostContainers = map[string]fleet.Reading{"h1": {State: fleet.Known, Why: fleet.TimedOut}}
		}},
	} {
		in := read()
		c.change(&in)
		if h.mendedBy(in)(c.r) {
			t.Errorf("%s: forgotten", name)
		}
	}
	// What is gone is forgotten: a stack, also one made again under its name,
	// and a host.
	again := read()
	again.Stacks = []*store.Stack{{ID: "b", Name: "web"}}
	again.Containers = []engine.ContainerInfo{down}
	if !h.mendedBy(again)(crash) {
		t.Error("a stack that is gone is kept")
	}
	gone := read()
	gone.Hosts = nil
	if !h.mendedBy(gone)(away) {
		t.Error("a host that is gone is kept")
	}
}

func TestWhoIsOfferedHide(t *testing.T) {
	t.Parallel()
	authn := testutil.Auth(t, auth.Config{User: "admin", Password: "synthetic-password"})
	h := newHandler(t, Deps{Auth: authn, Hidden: hidden.Open(filepath.Join(t.TempDir(), hidden.File))})
	items := map[string]attentionItem{
		"stack":       {code: findings.DeployFailed, about: findings.Subject{Stack: "local/web"}},
		"host":        {code: findings.DiskFull, about: findings.Subject{Host: "local"}},
		"Brine's own": {code: findings.BackupFailed, about: findings.Subject{Name: "Scheduled backup"}},
		"unreadable":  {code: findings.HiddenUnreadable},
	}
	offered := func(role auth.Role) string {
		id, err := authn.StartSession("sso:x", role)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, hiddenPath, nil)
		request.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: id})
		var got []string
		router := chi.NewRouter()
		router.Use(authn.Middleware)
		authn.SetRoutes(router)
		router.Get(hiddenPath, func(_ http.ResponseWriter, r *http.Request) {
			for name, item := range items {
				if h.mayHide(r, item) {
					got = append(got, name)
				}
			}
		})
		router.ServeHTTP(httptest.NewRecorder(), request)
		slices.Sort(got)
		return strings.Join(got, ", ")
	}
	for role, want := range map[auth.Role]string{
		auth.RoleViewer: "", auth.RoleDeployer: "host, stack", auth.RoleOwner: "Brine's own, host, stack",
	} {
		if got := offered(role); got != want {
			t.Errorf("%v is offered %q, want %q", role, got, want)
		}
	}
	// Without a browser session nobody is.
	for name, item := range items {
		if h.mayHide(httptest.NewRequest(http.MethodGet, "/", nil), item) {
			t.Error("offered without a session:", name)
		}
	}
}

func TestUntilWords(t *testing.T) {
	t.Parallel()
	zone, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 1, 4, 9, 30, 0, 0, time.UTC)
	for want, until := range map[string]time.Time{
		"": {}, "until 10:30": now.Add(time.Hour), "until tomorrow 08:00": time.Date(2027, 1, 5, 8, 0, 0, 0, time.UTC),
		"until 11 Jan 08:00": time.Date(2027, 1, 11, 8, 0, 0, 0, time.UTC),
	} {
		if got := untilWords(until, now, zone); got != want {
			t.Errorf("%v: %q, want %q", until, got, want)
		}
	}
}

// Where something hidden is wrong the headline does not say all is fine.
func TestHeadlineCountsWhatIsHidden(t *testing.T) {
	t.Parallel()
	if got := headlineText(headlineInput{Hidden: 2}); got != "2 hidden" {
		t.Errorf("%q", got)
	}
}
