package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// A recipe that names no engine says so, and names no other in its place. What
// it deploys is the same as with the engine named: no stack changes for it.
func TestEngineMayBeLeftOut(t *testing.T) {
	asRelease(t, "v0.43.0")
	const text = "config { name = \"app\"; ENGINE services { [\"web\"] { image = \"busybox\"; memLimit = 64.mib; ports { new Port { target = 80 } } } } }\n"
	var hashes []string
	for line, want := range map[string]string{"": "", `engine = "podman";`: "podman", `engine = "docker";`: "docker"} {
		c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + strings.Replace(text, "ENGINE", line, 1)})
		cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
		if err != nil || cfg.Engine != want {
			t.Fatalf("%q: %v, %v", line, cfg, err)
		}
		cfg.Services["web"].BaseDir = ""
		out, err := json.Marshal(cfg)
		if err != nil || strings.Contains(string(out), `"engine"`) != (want != "") {
			t.Errorf("%q: %v\n%s", line, err, out)
		}
		hash, err := ServiceConfigHash(cfg.Name, "web", cfg.Services["web"])
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, hash)
	}
	if hashes[0] != hashes[1] || hashes[0] != hashes[2] {
		t.Errorf("the engine is in the hash: %q", hashes)
	}
	for engine, accepted := range map[string]bool{`null`: true, `"docker"`: true, `""`: false, `"containerd"`: false} {
		raw := []byte(`{"engine": ` + engine + `, "services": {}}`)
		var cfg DillConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		if err := validateDecodedShape(raw, &cfg); (err == nil) != accepted {
			t.Errorf("engine %s: %v", engine, err)
		}
	}
}
