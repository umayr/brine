package web

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
)

// A Restore data is done once: the check plans the deploy it left without it,
// with the images it ran, and says that the restored image is running.
func TestDriftAfterARestore(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := dataRig(t, target)
			r.host.Steps = []*agentapi.PlannedSnapshot{{Service: "web", Action: "restore", SnapshotId: savedID, ImageId: "sha256:old"}}
			id := requestID(t, r.plan(restorePlan()))
			if w := r.post("/web/stacks/web/host/apply", map[string][]string{"request": {id}, "confirm": {"web"}}); w.Code != 200 {
				t.Fatalf("restore: %d %s", w.Code, w.Body.String())
			}
			r.host.Steps = nil
			// As Dill plans it: a request that restores replaces the service.
			r.host.Answer = func(req *agentapi.DeployRequest) []*agentapi.PlannedChange {
				verb := "none"
				if len(req.GetRestore()) > 0 {
					verb = "recreate"
				}
				return []*agentapi.PlannedChange{plannedContainer("web", verb)}
			}
			body := r.drift(t, "")
			if !strings.Contains(body, `data-drift="restored"`) || !strings.Contains(body, "running the restored image") {
				t.Fatalf("after a restore: %s", body)
			}
			if got := r.lastPlanned(); got.GetImages()["web"] != "sha256:old" {
				t.Fatalf("planned without the restored image: %v", got)
			}
			// What the records do not explain stays.
			r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
				return []*agentapi.PlannedChange{plannedContainer("web", "recreate", "env")}
			}
			if body := r.drift(t, "?fresh=1"); !strings.Contains(body, "changed outside Brine") {
				t.Fatalf("another change: %s", body)
			}
		})
	}
}

func plannedContainer(service, verb string, fields ...string) *agentapi.PlannedChange {
	c := &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "container", Name: "web-" + service, Service: service}}
	for _, name := range fields {
		c.Fields = append(c.Fields, &agentapi.PlannedField{Name: name})
	}
	return c
}

type oneValue struct{}

func (oneValue) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.NewValue([]byte("synthetic"))
}
func (oneValue) ManagedConnections() []secretproviders.Connection { return nil }

type writesAll struct{ refuse string }

func (w writesAll) Write(_ context.Context, _ string, r secretfiles.Requirement, _ []byte) error {
	if r.Name == w.refuse {
		return secretfiles.ErrExternal
	}
	return nil
}
func (writesAll) Remove(context.Context, string, string) error { return nil }
func (writesAll) Status(context.Context, string, secretfiles.Requirement) (string, bool, error) {
	return "present", true, nil
}

// managedSecrets records, as a deploy to h1 does, the files the deploy needed
// and those Brine wrote of them.
func (r *deployRig) managedSecrets(t *testing.T, external string, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	m := secretfiles.NewManager(secretfiles.NewStore(dir, r.store))
	m.Providers = oneValue{}
	revision := int64(0)
	var required []secretfiles.Requirement
	for _, name := range names {
		required = append(required, secretfiles.Requirement{Name: name, Mode: "0400"})
		binding := &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}
		if err := m.Store.Set("web", name, revision, "test", binding); err != nil {
			t.Fatal(err)
		}
		revision++
	}
	target := secretfiles.RemoteTarget("h1")
	_, err := m.Prepare(context.Background(), "web", target,
		func(context.Context) (secretfiles.Writer, error) { return writesAll{external}, nil },
		func(context.Context) ([]secretfiles.Requirement, error) { return required, nil })
	if (err != nil) != (external != "") {
		t.Fatalf("write: %v", err)
	}
	// The deploy that succeeded is the one that needed these.
	if err := m.Store.Submitted("web", target, "deploy", required); err != nil {
		t.Fatal(err)
	}
	if err := m.Store.Succeeded("web", target, "deploy"); err != nil {
		t.Fatal(err)
	}
	r.svc.Secrets = m
	return dir
}

// A secret file of a stack where Brine writes some or all of them is not said to
// be changed outside Brine, nor by whom: Dill does not name the file. A stack
// with none of Brine's, or records that cannot be read, leave it so.
func TestDriftOfASecretFile(t *testing.T) {
	changed := []*agentapi.PlannedChange{plannedContainer("web", "recreate", "secret_files")}
	for name, tc := range map[string]struct {
		setup func(*testing.T, *deployRig)
		want  string
	}{
		"Brine writes them": {func(t *testing.T, r *deployRig) { r.managedSecrets(t, "", "token") }, "secret_files"},
		"no record":         {func(*testing.T, *deployRig) {}, "changed"},
		"beside a file from elsewhere": {func(t *testing.T, r *deployRig) {
			r.managedSecrets(t, "", "token")
			// The deploy also needed a file that Brine has no binding for.
			target := secretfiles.RemoteTarget("h1")
			required := []secretfiles.Requirement{{Name: "other", Mode: "0400"}, {Name: "token", Mode: "0400"}}
			if err := r.svc.Secrets.Store.Submitted("web", target, "mixed", required); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.Secrets.Store.Succeeded("web", target, "mixed"); err != nil {
				t.Fatal(err)
			}
		}, "secret_files"},
		"all from elsewhere": {func(t *testing.T, r *deployRig) {
			r.managedSecrets(t, "token", "token")
		}, "changed"},
		"unreadable": {func(t *testing.T, r *deployRig) {
			dir := r.managedSecrets(t, "", "token")
			if err := os.WriteFile(filepath.Join(dir, "managed-secrets", "bindings.json"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "changed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := deployedRig(t)
			r.handler.EnableMetrics(r.svc.Store)
			tc.setup(t, r)
			r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange { return changed }
			body := r.drift(t, "")
			if !strings.Contains(body, `data-drift="`+tc.want+`"`) {
				t.Fatalf("want %s: %s", tc.want, body)
			}
			if tc.want == "secret_files" && (!strings.Contains(body, "a secret file changed since the last deploy") || strings.Contains(body, "outside Brine")) {
				t.Fatalf("words: %s", body)
			}
			hasSamples(t, r.scrape(), `brine_stack_drift_info{host="edge",stack="web",state="`+tc.want+`"} 1`)
		})
	}
}

// A service that Dill replaces only because one it depends on is replaced
// follows that one's explanation, and no other.
func TestDriftOfAServiceThatFollows(t *testing.T) {
	follows := func(service, owner, verb string) *agentapi.PlannedChange {
		c := plannedContainer(service, verb, "reason")
		c.Fields[0].After = "dependency " + owner + " replacement"
		return c
	}
	r := deployedRig(t)
	r.managedSecrets(t, "", "token")
	for name, tc := range map[string]struct {
		changes []*agentapi.PlannedChange
		want    string
	}{
		"follows": {[]*agentapi.PlannedChange{follows("c", "b", "restart"), follows("b", "a", "recreate"),
			plannedContainer("a", "recreate", "secret_files")}, "secret_files"},
		"follows an unexplained one": {[]*agentapi.PlannedChange{plannedContainer("a", "recreate", "env"), follows("b", "a", "recreate")}, "changed"},
		"follows none":               {[]*agentapi.PlannedChange{follows("b", "a", "recreate")}, "changed"},
	} {
		r.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange { return tc.changes }
		if body := r.drift(t, "?fresh=1"); !strings.Contains(body, `data-drift="`+tc.want+`"`) {
			t.Errorf("%s: %s", name, body)
		}
	}
}
