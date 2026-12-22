package agentcmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestPreparedStartupRequiresExplicitSeparateStore(t *testing.T) {
	root := t.TempDir()
	store, peer := filepath.Join(root, "candidate"), filepath.Join(root, "journal")
	for _, path := range []string{store, peer} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(store, alias); err != nil {
		t.Fatal(err)
	}
	prepare := httpsDeployGrants{"candidate-prepare": true}
	for _, test := range []struct {
		name, path      string
		grants          httpsDeployGrants
		native, managed bool
		other           string
		want, valid     bool
	}{
		{"default", "", nil, false, false, "", false, true},
		{"explicit prepare", store, prepare, true, true, peer, true, true},
		{"explicit apply", store, httpsDeployGrants{"candidate-apply": true}, true, true, peer, true, true},
		{"no grant", store, nil, true, true, peer, false, false},
		{"no store", "", prepare, true, true, peer, false, false},
		{"standalone", store, prepare, false, true, peer, false, false},
		{"unmanaged", store, prepare, true, false, peer, false, false},
		{"nested", store, prepare, true, true, root, false, false},
		{"alias", store, prepare, true, true, alias, false, false},
		{"missing", filepath.Join(root, "missing"), prepare, true, true, peer, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := checkPreparedStartup(test.path, test.grants, test.native, test.managed, test.other)
			if got != test.want || (err == nil) != test.valid {
				t.Fatal("unexpected result", got, err)
			}
		})
	}
}

func TestPreparedAgentPinsToolchainAndGrantPolicy(t *testing.T) {
	root := t.TempDir()
	exe, pkl := filepath.Join(root, "dill"), filepath.Join(root, "pkl")
	for _, path := range []string{exe, pkl} {
		if err := os.WriteFile(path, []byte("synthetic executable"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	store := historyDirectory(t)
	var execute PreparedExecutor = func(context.Context, context.Context, string, string, string, prepared.BoundUpdate, operation.ManagedExpectation, func() error) (*operation.Result, error) {
		t.Fatal("startup ran executor")
		return nil, nil
	}
	grants := httpsDeployGrants{"candidate-prepare": true, "status": true}
	open := func(t *testing.T, grants httpsDeployGrants, generation uint64) *preparedApplier {
		t.Helper()
		a, err := openPreparedAgent(store, exe, pkl, "unix:///fixture.sock", "synthetic-daemon", root, "synthetic-agent", generation, grants, execute, nil)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	backend := open(t, grants, 1)
	a, err := backend.current()
	if err != nil || backend.capture == nil || backend.execute == nil {
		t.Fatal("backend not bound", err)
	}
	if err := os.WriteFile(pkl, []byte("changed executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.current(); err == nil {
		t.Fatal("running agent accepted replaced Pkl")
	}
	if err := backend.store.Close(); err != nil {
		t.Fatal(err)
	}
	backend = open(t, grants, 1)
	b, err := backend.current()
	if err != nil || a.toolchain == b.toolchain || a.policy != b.policy {
		t.Fatal("toolchain change not independently bound", err)
	}
	if err := backend.store.Close(); err != nil {
		t.Fatal(err)
	}
	backend = open(t, httpsDeployGrants{"candidate-apply": true, "status": true}, 1)
	c, err := backend.current()
	if err != nil || c.policy == b.policy || c.target != b.target || c.toolchain != b.toolchain {
		t.Fatal("grant change not independently bound", err)
	}
	if err := backend.store.Close(); err != nil {
		t.Fatal(err)
	}
	backend = open(t, httpsDeployGrants{"candidate-apply": true, "status": true}, 2)
	defer backend.store.Close()
	d, err := backend.current()
	if err != nil || c.policy == d.policy || c.target != d.target {
		t.Fatal("enrollment generation change not bound", err)
	}
}
