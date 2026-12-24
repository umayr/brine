//go:build integration

package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func checksOf(checks []host.Check, id, service string) []host.Check {
	var out []host.Check
	for _, c := range checks {
		if c.ID == id && c.Resource.Service == service {
			out = append(out, c)
		}
	}
	return out
}

// A service updates on the port its own container holds, and another stack that
// wants the port, or binds what is not there, is declined before any change.
func TestHostApplyChecks(t *testing.T) {
	holder := newApplyFixture(t)
	port := freePort(t)
	published := fmt.Sprintf(`ports { new { target = 8080; published = %d } }`, port)
	holder.recipe(map[string]string{"web": sleeper(published)})
	request := holder.request()
	for _, value := range []string{"one", "two"} {
		request.Recipe.Variables = map[string]string{"VALUE": value}
		p := holder.plan(request)
		got := checksOf(p.Checks, host.CheckPort, "web")
		if len(got) != 1 || got[0].Status == host.CheckFail {
			t.Fatal(value, p.Checks)
		}
		// The second run replaces the container that holds the port.
		if value == "two" && got[0].Status != host.CheckPass {
			t.Fatal(value, got[0])
		}
		if res, err := holder.apply(request, p); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(value, err, failureDetail(err), res)
		}
	}
	p := holder.plan(request)
	if len(p.Images) != 1 || p.Images[0].ID == "" || len(p.Images[0].Services) != 1 {
		t.Fatal(p.Images)
	}

	// Another stack of the same host: a second host would leave a second state
	// marker on the engine, and the clean-up refuses to choose between them.
	copied := *holder
	other := &copied
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(holder.root, "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o600); err != nil {
		t.Fatal(err)
	}
	other.root, other.stack = root, holder.stack+"-other"
	cleanupStack(t, other.bin, "", other.stack)
	other.recipe(map[string]string{
		"web": sleeper(published),
		"db":  sleeper(`mounts { new BindMount { source = "./absent"; target = "/data" } }`),
	})
	second := other.request()
	second.Recipe.Variables = map[string]string{"VALUE": "one"}
	p = other.plan(second)
	for id, service := range map[string]string{host.CheckPort: "web", host.CheckBindSource: "db"} {
		if got := checksOf(p.Checks, id, service); len(got) != 1 || got[0].Status != host.CheckFail {
			t.Fatal(id, p.Checks)
		}
	}
	res, err := other.apply(second, p)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonCheckFailed || res.Outcome != host.OutcomeDeclined || len(failure.Checks) != 2 {
		t.Fatal(err, failureDetail(err), res)
	}
	if got := runEngine(t, other.env, "ps", "-aq", "--filter", "label=dill.stack="+other.stack); got != "" {
		t.Fatal("a declined request left containers:", got)
	}

	// Podman cannot take a colon in a device path: the refusal says so as a check too.
	if other.env != "podman" {
		return
	}
	other.recipe(map[string]string{"web": sleeper(`devices { new { hostPath = "/dev/a:b" } }`)})
	_, err = other.h.Plan(other.ctx, second)
	if !errors.As(err, &failure) || failure.Reason != host.ReasonEngineError || len(failure.Checks) != 1 || failure.Checks[0].ID != host.CheckDevices {
		t.Fatal(err, failureDetail(err))
	}
}
