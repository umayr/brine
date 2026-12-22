//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A failed check is part of a Plan and declines its Apply, and a repeated
// request ID says what failed.
func TestApplyDeclinesAFailedCheck(t *testing.T) {
	engine := newFakeEngine(t)
	engine.set(func() {
		engine.containers = []any{map[string]any{
			"Id": "1", "Names": []string{"/other"},
			"Ports": []map[string]any{{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"}},
		}}
	})
	schema, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	root := project(t, map[string]string{
		"dill.pkl": string(schema),
		"main.pkl": `amends "dill.pkl"
config { services { ["web"] { image = "busybox"; ports { new { target = 80; published = 8080 } } } } }
`,
	})
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, engine.Socket)
	options.PklPath, options.PklCacheDir = pkl.PklPath, pkl.PklCacheDir
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	request := host.Request{Action: host.Up, Stack: "demo", Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}}
	p, err := h.Plan(ctx, request)
	if err != nil {
		t.Fatal(err, err.(*host.Error).Detail)
	}
	if len(p.Checks) != 1 || p.Checks[0].ID != host.CheckPort || p.Checks[0].Status != host.CheckFail {
		t.Fatal(p.Checks)
	}
	if len(p.Images) != 1 || p.Images[0].Reference != "busybox" || p.Images[0].ID != "" || p.Images[0].Pull != host.PullMissing {
		t.Fatal(p.Images)
	}
	apply := host.ApplyRequest{Request: request, Digest: p.Digest, RequestID: strings.Repeat("a", 32)}
	for _, run := range []string{"first", "repeated"} {
		result, err := h.Apply(ctx, apply, nil)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != host.ReasonCheckFailed || result.Outcome != host.OutcomeDeclined {
			t.Fatal(run, err, result)
		}
		if !strings.Contains(failure.Detail, "port.available port 0.0.0.0:8080/tcp (service web)") {
			t.Fatal(run, failure.Detail)
		}
		if run == "first" && len(failure.Checks) != 1 {
			t.Fatal(failure.Checks)
		}
	}
}
