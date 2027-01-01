package web

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/destinations"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/testutil"
)

// destinationForm is the Settings form of one destination, with a reference for
// the password and, when given, one further variable.
func destinationValues(name, kind, address, connection string, variables ...string) url.Values {
	form := url.Values{"name": {name}, "kind": {kind}, "address": {address}, "keep": {"5"}, "read_days": {"3"},
		"variable": {""}, "connection": {connection}, "path": {""}, "key": {""}, "version": {""}}
	if connection != "" {
		form["path"], form["key"] = []string{"/approved"}, []string{"RESTIC_PASSWORD"}
	}
	for _, v := range variables {
		form.Add("variable", v)
		form.Add("connection", connection)
		form.Add("path", "/approved")
		form.Add("key", v)
		form.Add("version", "")
	}
	return form
}

func TestBackupDestinations(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	dir := t.TempDir()
	places := destinations.Open(dir)
	r.handler.Destinations = places
	variables, err := configvars.New(t.TempDir(), r.store)
	if err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.Variables = variables
	r.handler.Agent = hosttest.Local(t, agent.NewLocalAgent(r.local, runner), r.handler.Stacks, t.TempDir())
	r.remake(t)
	manager := secretfiles.NewManager(secretfiles.NewStore(t.TempDir(), r.store))
	manager.SetProviders(folderProviders{})
	r.handler.Secrets = manager

	nas := destinationValues("nas", "restic", "rest:http://nas:8000/app", "inf", "AWS_SECRET_ACCESS_KEY")
	const pick = "/web/stacks/synthetic/web/backups/destination"
	for path, form := range map[string]url.Values{
		"/settings/backup/destinations": nas, "/settings/backup/destinations/delete": {"name": {"nas"}}, pick: {"destination": {"nas"}},
	} {
		for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer()} {
			if w := r.do("POST", path, headers, form); w.Code < 400 && w.Code != 303 {
				t.Fatalf("%s %s: %d", who, path, w.Code)
			}
		}
	}
	if list, err := places.List(); err != nil || len(list) != 0 {
		t.Fatal("a refused request saved", list, err)
	}

	// An address that carries a password is refused without being repeated.
	for kind, address := range map[string]string{
		"restic": "rest:http://app:hunter2@nas:8000/app", "rclone": ":sftp,pass=hunter2:path",
	} {
		w := r.post("/settings/backup/destinations", destinationValues("bad", kind, address, ""))
		if body := w.Body.String(); strings.Contains(body, "hunter2") || !strings.Contains(body, "password") {
			t.Fatalf("%s: %d %s", kind, w.Code, body)
		}
	}
	if w := r.post("/settings/backup/destinations", nas); w.Header().Get("HX-Redirect") != "/settings/backup" {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if info, err := os.Stat(filepath.Join(dir, destinations.File)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("the file is not the owner's alone", err)
	}

	if w := r.post("/web/stacks/synthetic/nope/backups/destination", url.Values{"destination": {"nas"}}); w.Code != 404 {
		t.Fatalf("wrong stack: %d", w.Code)
	}
	if w := r.post(pick, url.Values{"destination": {"nas"}}); w.Code != 200 || !strings.Contains(w.Body.String(), "Variables and secrets set for nas") {
		t.Fatalf("choose: %d %s", w.Code, w.Body.String())
	}
	_, local, err := variables.Snapshot("web")
	want := map[string]string{"BACKUP_DESTINATION": "nas", "BACKUP_KIND": "restic", "BACKUP_ADDRESS": "rest:http://nas:8000/app",
		"BACKUP_KEEP": "5", "BACKUP_READ_DAYS": "3", "BACKUP_SECRETS": "AWS_SECRET_ACCESS_KEY"}
	if err != nil || !maps.Equal(local, want) {
		t.Fatal(local, err)
	}
	bound := func() map[string]secretfiles.Binding {
		t.Helper()
		snapshot, err := manager.Store.Load("web")
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Bindings
	}
	if b := bound(); len(b) != 2 || b["backup-password"].Key != "RESTIC_PASSWORD" || b["backup-aws-secret-access-key"].Folder != "/approved" {
		t.Fatal(b)
	}
	if body := r.do("GET", "/settings/backup", r.session, nil).Body.String(); !strings.Contains(body, `Used by <a href="/stacks/synthetic/web#backups">web</a>`) {
		t.Fatal("the stack is not named: ", body)
	}

	// Changing the destination changes no stack, and the stack says so.
	if w := r.post("/settings/backup/destinations", destinationValues("nas", "restic", "rest:http://other:8000/app", "")); w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Body.String())
	}
	if _, local, _ = variables.Snapshot("web"); !maps.Equal(local, want) {
		t.Fatal("the stack changed", local)
	}
	if body := r.do("GET", "/web/stacks/synthetic/web/backups", r.session, nil).Body.String(); !strings.Contains(body, "data-destination-differs") {
		t.Fatal("no notice: ", body)
	}
	// Choosing it again takes the change: its values are typed on the stack now,
	// so the earlier references go.
	if w := r.post(pick, url.Values{"destination": {"nas"}}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if _, local, _ = variables.Snapshot("web"); local["BACKUP_ADDRESS"] != "rest:http://other:8000/app" || local["BACKUP_SECRETS"] != "" || len(bound()) != 0 {
		t.Fatal(local, bound())
	}

	if w := r.post(pick, url.Values{"destination": {""}}); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if _, local, _ = variables.Snapshot("web"); len(local) != 0 {
		t.Fatal("still set", local)
	}
	if w := r.post(pick, url.Values{"destination": {"gone"}}); w.Code != 409 {
		t.Fatalf("unknown destination: %d", w.Code)
	}

	// An unreadable file is never taken as none.
	testutil.Write(t, filepath.Join(dir, destinations.File), "{")
	if body := r.do("GET", "/settings/backup", r.session, nil).Body.String(); !strings.Contains(body, "Destinations not readable") {
		t.Fatal(body)
	}
	if w := r.post("/settings/backup/destinations", nas); w.Header().Get("HX-Redirect") != "" {
		t.Fatal("saved over an unreadable file")
	}
}
