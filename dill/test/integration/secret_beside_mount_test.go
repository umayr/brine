//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A service with a secret that also binds an ordinary file under /run/secrets
// is deployed once: the plan after it has nothing to change.
func TestHostSecretBesideAnOrdinaryMount(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) { o.SecretsDir = filepath.Join(dir, "secrets") })
	if err := os.WriteFile(filepath.Join(f.root, "config.yaml"), []byte("ordinary: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	grant := host.SecretGrant{Name: "alerting", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	service := sleeper(fmt.Sprintf(`secrets { new { name = "alerting"; target = "/run/secrets/alerting.yaml"; uid = %d; gid = %d } }
  mounts { new BindMount { source = "./config.yaml"; target = "/run/secrets/config.yaml"; readOnly = true } }`, grant.UID, grant.GID))
	f.recipeWith(fmt.Sprintf(`name = %q; secrets { new { name = "alerting" } }`, f.stack), map[string]string{"web": service})
	if err := f.h.WriteSecret(f.ctx, f.stack, grant, []byte("synthetic")); err != nil {
		t.Fatal(err)
	}
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	p, err := f.h.Plan(f.ctx, r)
	if err != nil {
		if reasonOf(t, err) == host.ReasonSecretFilesUnsupported {
			t.Skip("the engine cannot mount secret files")
		}
		t.Fatal(err, failureDetail(err))
	}
	if res, err := f.apply(r, p); err != nil {
		t.Fatal(err, failureDetail(err), res)
	}
	if got := runEngine(t, f.env, "exec", f.stack+"_web", "cat", "/run/secrets/alerting.yaml", "/run/secrets/config.yaml"); got != "syntheticordinary: true" {
		t.Fatalf("the container reads %q", got)
	}
	for _, c := range f.plan(r).Changes {
		if c.Verb != host.VerbNone {
			t.Fatalf("the deployed stack is planned again: %s %s %+v", c.Verb, c.Resource.Name, c.Fields)
		}
	}
}
