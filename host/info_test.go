//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/umayr/dill/host"
)

func engineOptions(t *testing.T, kind host.EngineKind, socket string) host.Options {
	t.Helper()
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	return host.Options{Engine: kind, Socket: socket, StateDir: state, SecretsDir: "/run/dill/secrets", PklPath: "/usr/bin/pkl", PklCacheDir: "/var/cache/pkl"}
}

func TestInfoIdentifiesTheEngine(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []host.EngineKind{host.Docker, host.Podman} {
		t.Run(string(kind), func(t *testing.T) {
			engine := newFakeEngine(t)
			h, err := host.Open(ctx, engineOptions(t, kind, engine.Socket))
			if err != nil {
				var failure *host.Error
				errors.As(err, &failure)
				t.Fatal(err, failure.Detail)
			}
			defer h.Close()
			info := func() host.Info {
				t.Helper()
				got, err := h.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			want := "docker:DAEMON:ONE"
			if kind == host.Podman {
				want, err = host.EngineIdentity(host.Podman, "", "/var/lib/containers/storage", 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			first := info()
			if first.EngineID != want || first.API != host.APIVersion || first.Engine != kind || !first.SecretFiles || len(first.Actions) != 0 {
				t.Fatal(first)
			}
			// A renamed host is the same engine.
			engine.set(func() { engine.hostname = "two" })
			if again := info(); again.EngineID != first.EngineID {
				t.Fatal(again.EngineID)
			}
			engine.set(func() { engine.rootless = true })
			if rootless := info(); rootless.SecretFiles {
				t.Fatal(rootless)
			} else if kind == host.Podman {
				if want, _ := host.EngineIdentity(host.Podman, "", "/var/lib/containers/storage", 1000); rootless.EngineID != want {
					t.Fatal(rootless.EngineID)
				}
			}
			engine.set(func() { engine.daemonID, engine.graphRoot = "", "" })
			_, err = h.Info(ctx)
			refused(t, err, host.ReasonEngineUnavailable)
			_, err = host.Open(ctx, engineOptions(t, kind, engine.Socket))
			refused(t, err, host.ReasonEngineUnavailable)
			_, err = host.Open(ctx, engineOptions(t, kind, "unix:///nowhere/engine.sock"))
			refused(t, err, host.ReasonEngineUnavailable)
		})
	}
}

func refused(t *testing.T, err error, reason host.Reason) {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != reason {
		t.Fatal(err, "want", reason)
	}
}
