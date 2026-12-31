package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type backupFixtureDispatcher struct {
	hooksFixtureDispatcher
	refuse bool
}

func (d *backupFixtureDispatcher) Validate(context.Context, webhooks.Trigger) error {
	if d.refuse {
		return webhooks.ErrUnsupported
	}
	return nil
}
func (*backupFixtureDispatcher) BackupTargetID(*store.Stack) string { return "local_fixture" }

// backupRecipe stands in for the recipe of the rig's stack, "web".
func backupRecipe(t *testing.T, r *deployRig) hosttest.Recipe {
	t.Helper()
	runner := r.handler.Agent.Dill()
	runner.ResolveStack = func(string) (store.StackID, string, error) { return "web", "web", nil }
	return hosttest.FakeRecipe(t, runner)
}

const backupsTab = "/web/stacks/local/web/backups"

func (r *deployRig) backups() string {
	return r.do("GET", backupsTab, r.session, nil).Body.String()
}

// Only the owner's browser session changes anything; the owner's token may run
// a backup and read it, as with jobs. A stack whose recipe schedules none has
// none to run.
func TestStackBackupsPageAndAPI(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	backupRecipe(t, r).Jobs(t, "backup")
	for _, path := range []string{backupsTab + "/run", backupsTab + "/job"} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer()} {
			if w := r.do("POST", path, headers, nil); w.Code < 400 {
				t.Fatalf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	for _, path := range []string{backupsTab, "/api/stacks/local/web/backup"} {
		if w := r.do("GET", path, nil, nil); w.Code < 300 {
			t.Fatalf("signed out %s: %d", path, w.Code)
		}
	}
	if w := r.do("POST", "/api/stacks/local/web/backup", nil, nil); w.Code < 400 {
		t.Fatalf("signed out run: %d", w.Code)
	}
	if body := r.backups(); !strings.Contains(body, ">No backup<") || strings.Contains(body, "data-backup-now") {
		t.Fatalf("unset: %s", body)
	}
	if w := r.post(backupsTab+"/run", nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "This stack has no backup. Nothing was started.") {
		t.Fatalf("run unset: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("POST", "/api/stacks/local/web/backup", hostsBearer(), nil); w.Code != http.StatusConflict {
		t.Fatalf("API run unset: %d %s", w.Code, w.Body.String())
	}
	body := r.do("GET", "/api/stacks/local/web/backup", hostsBearer(), nil).Body.String()
	hasAll(t, "API", body, `"backup_job":""`, `"restore_proven":false`)
}

// backupOnceDispatcher answers one request with result, and then ends the run.
type backupOnceDispatcher struct {
	backupFixtureDispatcher
	result webhooks.TriggerResult
	ran    context.CancelFunc
}

func (d *backupOnceDispatcher) Execute(context.Context, webhooks.Trigger, webhooks.IncomingRequest) webhooks.TriggerResult {
	defer d.ran()
	return d.result
}
