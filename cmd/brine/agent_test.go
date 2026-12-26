package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/testutil"
)

// The image ends up in a command that the owner runs, so it must exist.
func TestPairingCommandNamesAnImageThatExists(t *testing.T) {
	defer func(v string) { version = v }(version)
	for _, test := range []struct{ version, image, want string }{
		{"v1.2.3", "", "ghcr.io/umayr/brine:v1.2.3"},
		{"v1.2.3", "registry.test/brine:mine", "registry.test/brine:mine"},
		{"dev", "registry.test/brine:mine", "registry.test/brine:mine"},
		{"dev", "", ""},
		{"v1.2.3-4-gabcdef-dirty", "", ""},
	} {
		version = test.version
		cfg := config.Default()
		cfg.DataDir, cfg.AgentImage = t.TempDir(), test.image
		if test.want == "" {
			// No image: Brine starts, and main turns pairing off.
			if got := agentImage(cfg); got != "" {
				t.Errorf("%+v: %q", test, got)
			}
			continue
		}
		paired, err := openHosts(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer paired.Close()
		join, err := paired.CreateJoin(t.Context(), hosts.JoinRequest{Name: "nas", Access: agentapi.Access_ACCESS_READ_ONLY, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: "https://brine.test"})
		if err != nil || !strings.Contains(join.Command, " "+test.want+" agent") {
			t.Errorf("%+v: %v", test, err)
		}
	}
}

func TestAgentImageCannotCarryShellSyntax(t *testing.T) {
	for _, image := range []string{"x;reboot", "x y", "$(id)", "-v", "x`id`", "x\nid", "x&&id"} {
		cfg := config.Default()
		cfg.AgentImage = image
		if cfg.Validate() == nil {
			t.Errorf("%q was accepted", image)
		}
	}
}

// A paired host's bind folder is private, inside the deploy directory, and the
// same for the same stack; a name that is not one folder is refused.
func TestPairedBindRoot(t *testing.T) {
	dir := t.TempDir()
	root := pairedBindRoot(dir)
	first, err := root("web")
	if err != nil || first != filepath.Join(dir, "stacks", "web") {
		t.Fatal(first, err)
	}
	if info, err := os.Stat(first); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", info, err)
	}
	if again, err := root("web"); err != nil || again != first {
		t.Fatal(again, err)
	}
	for _, name := range []string{"", ".", "..", "a/b", `a\b`, "../x", "a\x00b"} {
		if got, err := root(name); err == nil {
			t.Errorf("%q gave %q", name, got)
		}
	}
	testutil.OK(t, os.Chmod(first, 0o770))
	if _, err := root("web"); err == nil {
		t.Error("a folder others can write was used")
	}
}
