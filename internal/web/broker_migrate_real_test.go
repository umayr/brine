package web

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/secretbroker"
)

// Opt-in: needs a disposable engine holding a container the real broker
// deployed, and a Dill that matches. BRINE_MIGRATE_STACK names the stack,
// BRINE_MIGRATE_DILL and BRINE_MIGRATE_SOCKET the binary and the engine socket,
// BRINE_MIGRATE_ENGINE is docker or podman, BRINE_MIGRATE_PKL is optional.
func TestBrokerMigrationRealEngine(t *testing.T) {
	stack, binary, socket := os.Getenv("BRINE_MIGRATE_STACK"), os.Getenv("BRINE_MIGRATE_DILL"), os.Getenv("BRINE_MIGRATE_SOCKET")
	if stack == "" || binary == "" || socket == "" {
		t.Skip("needs a disposable engine with a real broker deployment")
	}
	kind := os.Getenv("BRINE_MIGRATE_ENGINE")
	if kind == "" {
		kind = "docker"
	}
	eng, err := engine.NewDockerEngineWithHost("unix://" + socket)
	if err != nil {
		t.Fatal(err)
	}
	run := dill.New(binary)
	run.Engine, run.Socket, run.PklBinary = kind, socket, os.Getenv("BRINE_MIGRATE_PKL")
	run.ResolveStack = func(string) (string, error) { return stack, nil }
	rig := newMigrationRigWith(t, migrationOptions{kind: secretbroker.ProviderVault, stack: stack, run: run, engine: eng})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	count := func() int {
		list, err := eng.ListContainers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, c := range list {
			if c.Labels["dill.stack"] == stack {
				n++
			}
		}
		return n
	}
	if count() == 0 {
		t.Fatal("the engine holds no container of the stack")
	}
	review := rig.do("GET", "/web/stacks/"+stack+"/broker-migration", nil, true).Body.String()
	t.Logf("review blocked=%v removal=%q", strings.Contains(review, "cannot be migrated"), review[strings.Index(review, "What Dill would remove"):][:200])
	if strings.Contains(review, "cannot be migrated") || !strings.Contains(review, "would remove") {
		t.Fatalf("real stack not offered for migration: %s", review)
	}
	if count() == 0 {
		t.Fatal("the review removed containers")
	}
	done := rig.do("POST", "/web/stacks/"+stack+"/broker/migrate", url.Values{"_csrf": {rig.csrf()}, "review": {rig.digest()}, "confirm": {stack}}, true).Body.String()
	if !strings.Contains(done, "Migrated.") {
		t.Fatalf("migration failed: %s", done)
	}
	if count() != 0 {
		t.Fatal("containers remain after the migration")
	}
	if protected, err := rig.svc.Protected(stack); err != nil || protected {
		t.Fatal("stack still protected")
	}
	snapshot, err := rig.secrets.Store.Load(stack)
	if err != nil || snapshot.Bindings["db-password"].Connection != "vault" {
		t.Fatal("binding missing")
	}
	t.Log("PASS real broker-deployed stack migrated: containers removed, binding created, protection lifted")
}
