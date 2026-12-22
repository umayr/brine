//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// Apply refuses, and records that it did, before it changes anything.
func TestApplyRefusals(t *testing.T) {
	ctx := context.Background()
	pkl := pklOptions(t)
	options := engineOptions(t, host.Docker, newFakeEngine(t).Socket)
	options.PklPath, options.PklCacheDir = pkl.PklPath, pkl.PklCacheDir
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
	root := project(t, map[string]string{
		"dill.pkl": string(contents),
		"main.pkl": "amends \"dill.pkl\"\nconfig { engine = \"docker\"; services { [\"web\"] { image = \"busybox\" } } }",
	})
	request := host.Request{Action: host.Up, Stack: "app", Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl"}}
	n := 0
	id := func() string { n++; return fmt.Sprintf("%032x", n) }
	reason := func(err error) host.Reason {
		t.Helper()
		var failure *host.Error
		if !errors.As(err, &failure) {
			t.Fatal(err)
		}
		return failure.Reason
	}

	// A request that is not one is not recorded.
	for name, test := range map[string]struct {
		apply  host.ApplyRequest
		reason host.Reason
	}{
		"id":     {host.ApplyRequest{RequestID: "XYZ", Request: request, Digest: "d"}, host.ReasonInvalidRequest},
		"digest": {host.ApplyRequest{RequestID: id(), Request: request}, host.ReasonInvalidRequest},
		"action": {host.ApplyRequest{RequestID: id(), Request: host.Request{Action: host.Action("bogus"), Stack: "app"}, Digest: "d"}, host.ReasonUnsupported},
	} {
		if _, err := h.Apply(ctx, test.apply, nil); reason(err) != test.reason {
			t.Error(name, err)
		}
	}
	if _, err := h.Status(ctx, fmt.Sprintf("%032x", 2)); reason(err) != host.ReasonNotFound {
		t.Error("a refused request was recorded", err)
	}

	// A held lock declines, and the ID stays used.
	first := id()
	release, err := h.HoldSecrets("app")
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Apply(ctx, host.ApplyRequest{RequestID: first, Request: request, Digest: "d"}, nil)
	if reason(err) != host.ReasonStackBusy || res.Outcome != host.OutcomeDeclined || res.Reason != host.ReasonStackBusy || res.RequestID != first {
		t.Fatal("secrets lock:", err, res)
	}
	release()
	if _, err := h.Apply(ctx, host.ApplyRequest{RequestID: first, Request: request, Digest: "d"}, nil); reason(err) != host.ReasonStackBusy {
		t.Fatal("a declined ID ran again:", err)
	}
	if got, err := h.Status(ctx, first); err != nil || got.Outcome != host.OutcomeDeclined {
		t.Fatal(got, err)
	}
	if _, err := h.Apply(ctx, host.ApplyRequest{RequestID: first, Request: host.Request{Action: host.Up, Stack: "app", Recipe: request.Recipe, Services: []string{"web"}}, Digest: "d"}, nil); reason(err) != host.ReasonRequestIDReused {
		t.Fatal("id reuse:", err)
	}
	release, err = h.HoldQualified(ctx, "DAEMON:ONE", "app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Apply(ctx, host.ApplyRequest{RequestID: id(), Request: request, Digest: "d"}, nil); reason(err) != host.ReasonStackBusy {
		t.Fatal("qualified journal lock:", err)
	}
	release()

	// A panic is recorded and releases every lock.
	host.SetApplyHook(func(point string) {
		if point == "locked" {
			panic("planted-secret-value")
		}
	})
	panicked := id()
	res, err = h.Apply(ctx, host.ApplyRequest{RequestID: panicked, Request: request, Digest: "d"}, nil)
	host.SetApplyHook(nil)
	if reason(err) != host.ReasonInternal || res.Outcome != host.OutcomeDeclined || strings.Contains(fmt.Sprint(res, err), "planted") {
		t.Fatal("panic:", err, res)
	}
	if _, err := h.Apply(ctx, host.ApplyRequest{RequestID: id(), Request: request, Digest: "d"}, nil); reason(err) == host.ReasonStackBusy || reason(err) == host.ReasonStackBlocked {
		t.Fatal("a panic left a lock", err)
	}
}
