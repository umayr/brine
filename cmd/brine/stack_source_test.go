package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
)

func TestStackPathResolverFindsSafeSibling(t *testing.T) {
	st, e := testutil.NewFSStore(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	stack, e := st.Create("demo", "recipe")
	if e != nil {
		t.Fatal(e)
	}
	if e = st.WriteFile("demo", "service.pkl", "sibling"); e != nil {
		t.Fatal(e)
	}
	resolve := stackPathResolver(st)
	_, name, e := resolve(filepath.Join(filepath.Dir(stack.PklPath), "service.pkl"))
	if e != nil || name != "demo" {
		t.Fatalf("sibling resolution: %q %v", name, e)
	}
	if _, _, e = resolve(filepath.Join(filepath.Dir(stack.PklPath), "missing.pkl")); e == nil {
		t.Fatal("missing file resolved")
	}
	outside := filepath.Join(t.TempDir(), "outside.pkl")
	if e = os.WriteFile(outside, []byte("outside"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(outside, filepath.Join(filepath.Dir(stack.PklPath), "link.pkl")); e != nil {
		t.Fatal(e)
	}
	if _, _, e = resolve(filepath.Join(filepath.Dir(stack.PklPath), "link.pkl")); e == nil {
		t.Fatal("symlink resolved")
	}
}
func TestRelativeDataDirIsNormalizedBeforeStackPaths(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = "relative-brine-data"
	expected, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err = normalizeDataDir(cfg); err != nil || cfg.DataDir != expected {
		t.Fatalf("data directory normalization: %q %v", cfg.DataDir, err)
	}
}

func TestEffectiveLegacyHostUsesResolvedInventoryEndpoint(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///synthetic/nondefault.sock")
	cfg := config.Default()
	cfg.EngineSocket = ""
	host := effectiveEngineHost(cfg)
	if host != "unix:///synthetic/nondefault.sock" {
		t.Fatalf("unexpected resolved host: %s", host)
	}
	cfg.EngineSocket = "/synthetic/operator.sock"
	if got := effectiveEngineHost(cfg); got != "unix:///synthetic/operator.sock" {
		t.Fatalf("unexpected explicit host: %s", got)
	}
}
