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

func TestStatusFenceAcknowledge(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	options := host.Options{Engine: host.Docker, Socket: newFakeEngine(t).Socket, StateDir: state, SecretsDir: "/run/dill/secrets", PklPath: "/usr/bin/pkl", PklCacheDir: "/var/cache/pkl"}
	open := func() *host.Host {
		h, err := host.Open(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	refused := func(err error, reason host.Reason) {
		t.Helper()
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != reason {
			t.Fatal(err, "want", reason)
		}
	}
	id := strings.Repeat("a", 32)
	h := open()
	_, err := h.Status(ctx, id)
	refused(err, host.ReasonNotFound)
	_, err = h.Status(ctx, "../x")
	refused(err, host.ReasonInvalidRequest)
	if r, err := h.Fence(ctx, id); err != nil || r.Outcome != host.OutcomeDeclined || r.Reason != host.ReasonFenced {
		t.Fatal(r, err)
	}
	h.Close()
	h = open() // after a restart
	defer h.Close()
	if r, err := h.Status(ctx, id); err != nil || r.Reason != host.ReasonFenced {
		t.Fatal(r, err)
	}
	_, err = h.Acknowledge(ctx, id)
	refused(err, host.ReasonInvalidRequest)

	for name, bad := range map[string]func(*host.Options){
		"relative state": func(o *host.Options) { o.StateDir = "state" },
		"engine":         func(o *host.Options) { o.Engine = "" },
		"socket":         func(o *host.Options) { o.Socket = "tcp://127.0.0.1:1" },
		"no pkl":         func(o *host.Options) { o.PklPath = "" },
	} {
		changed := options
		bad(&changed)
		if _, err := host.Open(ctx, changed); err == nil {
			t.Fatal(name)
		}
	}
	options.StateDir = t.TempDir() + "/missing"
	_, err = host.Open(ctx, options)
	refused(err, host.ReasonStateUnavailable)
}
