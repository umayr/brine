//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Services that share a network have secrets as others do: a changed one of the
// owner replaces the owner and its consumer, and one of the consumer only that.
func TestNetworkOwnerSecrets(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) { o.SecretsDir = filepath.Join(dir, "secrets") })
	uid, gid := int64(os.Getuid()), int64(os.Getgid())
	with := func(secret, more string) string {
		return sleeper(fmt.Sprintf(`secrets { new { name = %q; target = "/run/secrets/key"; uid = %d; gid = %d } }; %s`, secret, uid, gid, more))
	}
	f.recipeWith(fmt.Sprintf(`name = %q; secrets { new { name = "vpn-key" } new { name = "app-key" } }`, f.stack),
		map[string]string{"vpn": with("vpn-key", ""), "app": with("app-key", `networkOwner = "vpn"`)})
	write := func(secret, value string) {
		t.Helper()
		if err := f.h.WriteSecret(f.ctx, f.stack, host.SecretGrant{Name: secret, UID: uid, GID: gid, Mode: 0o400}, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(service, format string) string {
		return runEngine(t, f.env, "inspect", "--format", format, f.stack+"_"+service)
	}
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": "x"}
	up := func() (vpn, app string) {
		t.Helper()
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
		vpn, app = inspect("vpn", "{{.Id}}"), inspect("app", "{{.Id}}")
		if on := inspect("app", "{{.HostConfig.NetworkMode}}"); on != "container:"+vpn {
			t.Fatalf("the consumer is on %s, the owner is %s", on, vpn)
		}
		for _, c := range f.plan(r).Changes {
			if c.Verb != host.VerbNone {
				t.Fatalf("planned again: %s %s", c.Verb, c.Resource.Name)
			}
		}
		return vpn, app
	}
	reads := func(service, want string) {
		t.Helper()
		if got := runEngine(t, f.env, "exec", f.stack+"_"+service, "cat", "/run/secrets/key"); got != want {
			t.Errorf("%s reads %q, want %q", service, got, want)
		}
	}

	write("vpn-key", "synthetic-1")
	write("app-key", "synthetic-2")
	vpn, app := up()
	reads("vpn", "synthetic-1")
	reads("app", "synthetic-2")

	write("vpn-key", "synthetic-3")
	vpn2, app2 := up()
	if vpn2 == vpn || app2 == app {
		t.Error("a changed secret of the owner left a container")
	}
	reads("vpn", "synthetic-3")

	write("app-key", "synthetic-4")
	vpn3, app3 := up()
	if vpn3 != vpn2 || app3 == app2 {
		t.Error("a changed secret of the consumer replaced the owner, or not the consumer")
	}
	reads("app", "synthetic-4")
}
