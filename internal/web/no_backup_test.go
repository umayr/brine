package web

import (
	"bytes"
	"html"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hidden"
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
	alerts, _, told, needs, waits := dashboardNews(oneRowOfNoBackup(noBackupOf("media")), nil, rows, false, may{})
	if len(alerts) != 2 || needs != 0 || waits != 1 || !told["local/media"] {
		t.Errorf("one stack with an update: %+v needs %d waits %d told %v", alerts, needs, waits, told)
	}
	alerts, _, told, needs, waits = dashboardNews(oneRowOfNoBackup(noBackupOf("media", "shop")), nil, nil, false, may{})
	if len(alerts) != 1 || len(alerts[0].Stacks) != 2 || needs != 0 || waits != 1 || told["local/media"] {
		t.Errorf("many: %+v needs %d waits %d told %v", alerts, needs, waits, told)
	}
}

// The tab says No backup with Hide, says until when once hidden, and offers
// neither once a schedule is saved.
func TestBackupsTabHidesNoBackup(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	svc, err := webhooks.Open(webhooks.Config{Directory: t.TempDir() + "/hooks", EncryptionKey: bytes.Repeat([]byte("k"), 32)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	r.handler.Webhooks, r.handler.Triggers = svc, &backupFixtureDispatcher{}
	r.handler.Hidden = hidden.Open(filepath.Join(t.TempDir(), hidden.File))
	backupRecipe(t, r).Jobs(t, "backup")
	r.local.Add(engine.ContainerInfo{Name: "web-db", Stack: "web", State: "running", Status: "Up", WritesStorage: true})
	const tab = "/web/stacks/local/web/backups"
	get := func() string { return r.do("GET", tab, r.session, nil).Body.String() }
	body := get()
	hasAll(t, "not hidden", body, "No backup", `id="hide-backup"`)
	keys := regexp.MustCompile(`data-hide-keys="([^"]+)"`).FindStringSubmatch(body)
	if keys == nil {
		t.Fatal("no keys:", body)
	}
	if w := r.post(hiddenPath, url.Values{"for": {"keep"}, "key": {html.UnescapeString(keys[1])}}); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body = get()
	hasAll(t, "hidden", body, "No backup, hidden", `id="show-backup"`)
	if strings.Contains(body, `id="hide-backup"`) {
		t.Error("Hide beside Show:", body)
	}

	// The stack's page asks for its own line.
	if w := r.do("GET", hiddenPath+"?stack=web", r.session, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-hidden") {
		t.Fatalf("the stack's hidden: %d %s", w.Code, w.Body)
	}

	form := url.Values{"job": {"backup"}, "at": {"03:00"}, "zone": {"UTC"}, "max_age_hours": {"36"}}
	if w := r.post(tab, form); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "-backup\"") {
		t.Fatalf("saving a schedule: %d %s", w.Code, w.Body)
	}
}
