package web

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// noBackupOf is the queue of stacks that write to storage and have no schedule.
func noBackupOf(names ...string) []attentionItem {
	in := attentionInput{Now: attentionNow, Facts: findings.Facts{StacksRead: findings.Done, ContainersRead: findings.Done, StackBackupsRead: findings.Done}}
	for _, name := range names {
		in.Stacks = append(in.Stacks, &store.Stack{ID: store.StackID(name), Name: name})
		in.Containers = append(in.Containers, engine.ContainerInfo{ID: name, Name: name + "-web", Stack: name, State: "running", Status: "Up", WritesStorage: true})
	}
	return buildAttention(in)
}

func TestStacksWithNoBackupAreOneRow(t *testing.T) {
	t.Parallel()
	if got := summarize(noBackupOf("shop", "media", "files")); len(got) != 3 {
		t.Fatal("a program is told of each:", got)
	}
	one := oneRowOfNoBackup(noBackupOf("media"))
	if len(one) != 1 || one[0].Title != "media" || one[0].Href != "/stacks/local/media?tab=backups" || one[0].Stacks != nil || one[0].Level() != "waiting" {
		t.Fatalf("one stack: %+v", one)
	}
	items := noBackupOf("shop", "media", "files")
	got := oneRowOfNoBackup(items)
	want := []attentionStack{{Name: "files", Href: "/stacks/local/files?tab=backups"}, {Name: "media", Href: "/stacks/local/media?tab=backups"}, {Name: "shop", Href: "/stacks/local/shop?tab=backups"}}
	if len(got) != 1 || got[0].Title != "3 stacks" || got[0].Kind != "No backup" || got[0].Href != "" || !slices.Equal(got[0].Stacks, want) {
		t.Fatalf("many: %+v", got)
	}
	if len(items) != 3 || items[0].Title != "files" {
		t.Errorf("what was grouped is changed: %+v", items)
	}
}

// The Dashboard still says of a stack what its row has to say, and counts one
// with no backup once.
func TestDashboardNewsOfNoBackup(t *testing.T) {
	t.Parallel()
	rows := []stackRow{{Stack: &store.Stack{Name: "media"}, At: "local/media", stackFacts: stackFacts{Level: levelWaiting, Words: wordsUpdate}}}
	alerts, _, told, needs, waits := dashboardNews(oneRowOfNoBackup(noBackupOf("media")), rows, false, may{})
	if len(alerts) != 2 || needs != 0 || waits != 1 || !told["local/media"] {
		t.Errorf("one stack with an update: %+v needs %d waits %d told %v", alerts, needs, waits, told)
	}
	alerts, _, told, needs, waits = dashboardNews(oneRowOfNoBackup(noBackupOf("media", "shop")), nil, false, may{})
	if len(alerts) != 1 || len(alerts[0].Stacks) != 2 || needs != 0 || waits != 1 || told["local/media"] {
		t.Errorf("many: %+v needs %d waits %d told %v", alerts, needs, waits, told)
	}
}

func TestBackupsTabSaysNotNeeded(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	backupRecipe(t, r).Jobs(t, "backup")
	const tab, path = "/web/stacks/local/web/backups", "/web/stacks/local/web/backups/not-needed"
	get := func() string { return r.do("GET", tab, r.session, nil).Body.String() }
	kept := func() bool {
		t.Helper()
		st, err := r.handler.Stacks.Get("web")
		if err != nil {
			t.Fatal(err)
		}
		return st.BackupNotNeeded
	}
	hasAll(t, "unset", get(), "No backup scheduled", ">Not needed</button>")
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer()} {
		if w := r.do("POST", path, headers, url.Values{"not_needed": {"true"}}); w.Code < 400 {
			t.Fatalf("%s: %d", who, w.Code)
		}
	}
	if w := r.post(path, url.Values{"not_needed": {"yes"}}); w.Code != http.StatusBadRequest || kept() {
		t.Fatalf("a value that is none: %d", w.Code)
	}
	w := r.post(path, url.Values{"not_needed": {"true"}})
	if w.Code != http.StatusOK || !kept() {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	hasAll(t, "set", w.Body.String(), "Backup not needed", ">Needed</button>")
	if w := r.post(path, url.Values{"not_needed": {"false"}}); w.Code != http.StatusOK || kept() {
		t.Fatalf("back again: %d", w.Code)
	}

	// Saving a schedule clears it, and the tab offers it no longer.
	r.post(path, url.Values{"not_needed": {"true"}})
	form := url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"UTC"}, "max_age_hours": {"36"}}
	if w := r.post(tab, form); w.Code != http.StatusOK || kept() || strings.Contains(w.Body.String(), "data-backup-need") {
		t.Fatalf("saving a schedule: %d %v %s", w.Code, kept(), w.Body)
	}
	if rows, err := svc.Triggers(context.Background()); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
}
