//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// What Plan refuses before it asks the engine anything.
func TestPlanRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.PklPath = pkl.PklPath
	// No component of the secrets directory may be a symlink.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	options.SecretsDir = filepath.Join(dir, "secrets")
	h, err := host.Open(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	schema, err := filepath.Abs("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(schema)
	if err != nil {
		t.Fatal(err)
	}
	amends := "amends \"dill.pkl\"\n"
	root := project(t, map[string]string{
		"dill.pkl":      string(contents),
		"main.pkl":      amends + `engine = "docker"; services { ["web"] { image = "busybox"; restart = "no" } }`,
		"broken.pkl":    amends + `name = 1`,
		"ungranted.pkl": amends + `engine = "docker"; secrets { "db" }; services { ["web"] { image = "busybox"; restart = "no" } }`,
		"secrets.pkl":   amends + `name = "app"; engine = "docker"; secrets { "db" }; services { ["web"] { image = "busybox"; restart = "no"; secrets { ["db"] {} } } }`,
		"conflict.pkl":  amends + `name = "app"; engine = "docker"; secrets { "db" }; services { ["web"] { image = "busybox"; restart = "no"; secrets { ["db"] {} } } ["other"] { image = "busybox"; restart = "no"; secrets { ["db"] { uid = 10 } } } }`,
	})
	recipe := func(file string) *host.Recipe { return &host.Recipe{Root: root, Entrypoint: file} }
	up := func(change func(*host.Request)) host.Request {
		r := host.Request{Action: host.Up, Stack: "app", Recipe: recipe("main.pkl")}
		change(&r)
		return r
	}
	// A declared secret no service is granted ties nothing to the stack's name,
	// as with up: whatever the fake engine then fails at, it is not a refusal.
	_, err = h.Plan(ctx, up(func(r *host.Request) { r.Recipe, r.Stack = recipe("ungranted.pkl"), "Media_2" }))
	var refusal *host.Error
	if errors.As(err, &refusal) && (refusal.Reason == host.ReasonInvalidConfig || refusal.Reason == host.ReasonInvalidRequest) {
		t.Fatal(refusal.Reason, refusal.Detail)
	}
	for name, test := range map[string]struct {
		request host.Request
		reason  host.Reason
	}{
		"teardown has a recipe": {up(func(r *host.Request) { r.Action, r.Recipe = host.Teardown, nil }), host.ReasonInvalidRequest},
		"rm services need one":  {up(func(r *host.Request) { r.Action, r.Recipe, r.Services = host.Remove, nil, []string{"web"} }), host.ReasonInvalidRequest},
		"teardown is whole":     {up(func(r *host.Request) { r.Action, r.Services = host.Teardown, []string{"web"} }), host.ReasonInvalidRequest},
		"force images on down":  {up(func(r *host.Request) { r.Action, r.ForceImageRemoval = host.Down, true }), host.ReasonInvalidRequest},
		"stop has no timeout":   {up(func(r *host.Request) { r.Action, r.Timeout = host.Stop, time.Second }), host.ReasonInvalidRequest},
		"other action":          {up(func(r *host.Request) { r.Action = "bogus" }), host.ReasonUnsupported},
		"no action":             {up(func(r *host.Request) { r.Action = "" }), host.ReasonUnsupported},
		"no recipe":             {up(func(r *host.Request) { r.Recipe = nil }), host.ReasonInvalidRequest},
		"no stack":              {up(func(r *host.Request) { r.Stack = "" }), host.ReasonInvalidRequest},
		"job field":             {up(func(r *host.Request) { r.JobName = "x" }), host.ReasonInvalidRequest},
		"prune selection":       {up(func(r *host.Request) { r.Prune, r.Services = true, []string{"web"} }), host.ReasonInvalidRequest},
		"no-deps alone":         {up(func(r *host.Request) { r.NoDeps = true }), host.ReasonInvalidRequest},
		"pull":                  {up(func(r *host.Request) { r.Pull = "sometimes" }), host.ReasonInvalidRequest},
		"service":               {up(func(r *host.Request) { r.Services = []string{"absent"} }), host.ReasonInvalidRequest},
		"recipe":                {up(func(r *host.Request) { r.Recipe = recipe("broken.pkl") }), host.ReasonEvaluationFailed},
		"secret stack":          {up(func(r *host.Request) { r.Recipe, r.Stack = recipe("secrets.pkl"), "Media_2" }), host.ReasonInvalidRequest},
		"missing secret":        {up(func(r *host.Request) { r.Recipe = recipe("secrets.pkl") }), host.ReasonSecretFileUnavailable},
	} {
		_, err := h.Plan(ctx, test.request)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != test.reason {
			t.Error(name, err)
			continue
		}
		if name == "missing secret" && (len(failure.Secrets) != 1 || failure.Secrets[0].Name != "db" || failure.Secrets[0].Status != host.SecretMissing) {
			t.Error(name, failure.Secrets)
		}
	}
	// No file satisfies two grants that differ: the refusal says whose they are.
	_, err = h.Plan(ctx, up(func(r *host.Request) { r.Recipe = recipe("conflict.pkl") }))
	const said = "Secret db is granted with different uid, gid or mode: the service other has uid 10, gid 0, mode 0400; the service web has uid 0, gid 0, mode 0400. " +
		"Give every grant of it the same uid, gid and mode in the recipe."
	if !errors.As(err, &refusal) || refusal.Reason != host.ReasonSecretFileUnavailable || refusal.Detail != said {
		t.Fatalf("conflicting grants: %v %+v", err, refusal)
	}
}
