//go:build integration

package integration

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Without SELinux an engine takes the option and labels nothing; only Docker
// reports it. A missing source is still refused, though Docker alone would make it.
func TestRelabelledBind(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	f := processFixture{root: root, engine: env.engine, cfg: filepath.Join(t.TempDir(), "compose.pkl"),
		stack: fmt.Sprintf("dill-it-%s-relabel-%d", env.engine, time.Now().UnixNano())}
	cleanupStack(t, bin, f.cfg, f.stack)
	src := t.TempDir()
	mount := func(source, relabel string) {
		f.write(t, fmt.Sprintf("      mounts { new BindMount { source = %q; target = \"/data\"%s } }", source, relabel))
	}
	mount(src, `; relabel = "private"`)
	runDill(t, true, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if got := runEngine(t, env.engine, "inspect", "--format", `{{range .Mounts}}{{.Mode}}{{end}}`, f.stack+"_app"); got != "Z" && env.engine == "docker" {
		t.Fatalf("mode = %q, want Z", got)
	}
	assertNoopPlan(t, bin, f.cfg, 1)
	mount(src, "")
	if out := runDill(t, false, bin, "-f", f.cfg, "plan", "--format", "json"); !strings.Contains(out, map[string]string{"docker": "volume./data", "podman": "config_hash"}[env.engine]) {
		t.Fatalf("no relabel diff: %s", out)
	}
	missing := filepath.Join(src, "missing")
	mount(missing, `; relabel = "shared"`)
	runDill(t, false, bin, "-f", f.cfg, "--timeout", testTimeout(), "up")
	if left, _ := filepath.Glob(missing); left != nil {
		t.Fatal("the missing source was made")
	}
}
