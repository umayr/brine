//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/coordination"
)

// openHost opens a Host on new folders. The engine is not contacted.
func openHost(t *testing.T) (*host.Host, host.Options) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	options := host.Options{Engine: host.Docker, Socket: newFakeEngine(t).Socket, StateDir: state, SecretsDir: filepath.Join(dir, "secrets"), PklPath: "/usr/bin/pkl"}
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h, options
}

func refusedWith(t *testing.T, err error, reason host.Reason) {
	t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != reason {
		t.Fatal(err, "want", reason)
	}
}

func TestSecretWriteStatusRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, options := openHost(t)
	grant := host.SecretGrant{Name: "db", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	status := func(want host.SecretFileStatus, managed bool, grants ...host.SecretGrant) {
		t.Helper()
		got, err := h.SecretStatus(ctx, "app", grants)
		if err != nil || len(got) != len(grants) || got[0].Status != want || got[0].Managed != managed || got[0].SecretGrant != grants[0] {
			t.Fatal(got, err, "want", want, managed)
		}
	}
	status(host.SecretMissing, false, grant)
	const value = "planted-secret-value"
	if err := h.WriteSecret(ctx, "app", grant, []byte(value)); err != nil {
		t.Fatal(err)
	}
	status(host.SecretPresent, true, grant)
	other := grant
	other.Mode = 0o440
	status(host.SecretModeMismatch, true, other)

	// A file Dill did not write is left alone.
	external := filepath.Join(options.SecretsDir, "app", "mine")
	if err := os.WriteFile(external, []byte(value), 0o400); err != nil {
		t.Fatal(err)
	}
	mine := grant
	mine.Name = "mine"
	err := h.WriteSecret(ctx, "app", mine, []byte("new"))
	refusedWith(t, err, host.ReasonSecretFileExternal)
	_, err = h.RemoveSecret(ctx, "app", "mine")
	refusedWith(t, err, host.ReasonSecretFileExternal)

	for name, err := range map[string]error{
		"empty":     h.WriteSecret(ctx, "app", grant, nil),
		"too large": h.WriteSecret(ctx, "app", grant, make([]byte, 65537)),
		"mode":      h.WriteSecret(ctx, "app", host.SecretGrant{Name: "db", Mode: 0o644}, []byte("x")),
		"stack":     h.WriteSecret(ctx, "../app", grant, []byte("x")),
		"name":      h.WriteSecret(ctx, "app", host.SecretGrant{Name: "A", Mode: 0o400}, []byte("x")),
	} {
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != host.ReasonInvalidRequest {
			t.Error(name, err)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Error(name, "value in error")
		}
	}
	_, err = h.SecretStatus(ctx, "app", []host.SecretGrant{grant, grant})
	refusedWith(t, err, host.ReasonInvalidRequest)
	_, err = h.SecretStatus(ctx, "App", []host.SecretGrant{grant})
	refusedWith(t, err, host.ReasonInvalidRequest)
	if got, err := h.SecretStatus(ctx, "Media_2", nil); err != nil || got == nil || len(got) != 0 {
		t.Fatal(got, err)
	}

	if removed, err := h.RemoveSecret(ctx, "app", "db"); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if removed, err := h.RemoveSecret(ctx, "app", "db"); err != nil || removed {
		t.Fatal(removed, err)
	}
	status(host.SecretMissing, false, grant)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	refusedWith(t, h.WriteSecret(cancelled, "app", grant, []byte("x")), host.ReasonCancelled)
	status(host.SecretMissing, false, grant)
}

func TestSecretRequirements(t *testing.T) {
	t.Parallel()
	options := pklOptions(t)
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(ctx, host.Options{Engine: host.Docker, Socket: newFakeEngine(t).Socket, StateDir: dir, SecretsDir: "/run/dill/secrets", PklPath: options.PklPath})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	schema, err := filepath.Abs("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	amends := "amends \"" + schema + "\"\n"
	const stack = `name = "app"
engine = "docker"
secrets { "zz"; "db"; "unused" }
services {
  ["web"] {
    image = "busybox"
    restart = "no"
    secrets {
      ["zz"] {}
      ["db"] { uid = 10; gid = 11; mode = 288 }
    }
  }
}`
	conflict := strings.Replace(stack, "services {\n", `services {
    ["other"] { image = "busybox"; restart = "no"; secrets { ["db"] {} } }
`, 1)
	const plain = `name = "app"; engine = "docker"; services { ["web"] { image = "busybox"; restart = "no" } }`
	// Declared but granted to no service.
	const ungranted = `name = "app"; engine = "docker"; secrets { "db" }; services { ["web"] { image = "busybox"; restart = "no" } }`
	// Granted, never declared.
	const undeclared = `name = "app"; engine = "docker"; services { ["web"] { image = "busybox"; restart = "no"; secrets { ["db"] {} } } }`
	root := project(t, map[string]string{"main.pkl": amends + stack, "conflict.pkl": amends + conflict, "broken.pkl": amends + "name = 1", "plain.pkl": amends + plain, "ungranted.pkl": amends + ungranted, "undeclared.pkl": amends + undeclared,
		"read.pkl": amends + strings.Replace(stack, `"app"`, `read("env:NAME")`, 1)})
	requirements := func(name, file string) ([]host.SecretGrant, error) {
		entrypoint, err := filepath.Rel("/", filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		return h.SecretRequirements(ctx, name, host.Recipe{Root: "/", Entrypoint: entrypoint})
	}
	got, err := requirements("app", "main.pkl")
	if err != nil || len(got) != 2 || got[0].Name != "db" || got[0].UID != 10 || got[0].GID != 11 || got[0].Mode != 0o440 || got[1].Name != "zz" {
		t.Fatal(got, err)
	}
	// Validate, which asks no host, names the same files.
	below, err := filepath.Rel("/", root)
	if err != nil {
		t.Fatal(err)
	}
	if v := validate(t, "/", filepath.Join(below, "main.pkl"), nil, nil); !v.Valid || !slices.Equal(v.Secrets, got) || v.SecretsConflict {
		t.Fatal(v)
	}
	if v := validate(t, "/", filepath.Join(below, "conflict.pkl"), nil, nil); !v.Valid || !v.SecretsConflict {
		t.Fatal(v)
	}
	// Without secrets neither the stack's name nor the recipe's matters.
	for _, file := range []string{"plain.pkl", "ungranted.pkl"} {
		for _, name := range []string{"app", "Media_2", "7days", "another"} {
			if got, err := requirements(name, file); err != nil || got == nil || len(got) != 0 {
				t.Fatal(file, name, got, err)
			}
		}
	}
	_, err = requirements("Media_2", "main.pkl")
	refusedWith(t, err, host.ReasonInvalidRequest)
	// The refusal says which two names differ, but no variable's value.
	_, err = requirements("another", "main.pkl")
	refusedWith(t, err, host.ReasonInvalidRequest)
	if _, detail := reasonDetail(t, err); !strings.Contains(detail, `the recipe's name is "app" but the stack is named "another"`) {
		t.Fatal(detail)
	}
	_, err = h.SecretRequirements(ctx, "another", host.Recipe{Root: "/", Entrypoint: filepath.Join(below, "read.pkl"), Variables: map[string]string{"NAME": "sentinel-name"}})
	refusedWith(t, err, host.ReasonInvalidRequest)
	if _, detail := reasonDetail(t, err); strings.Contains(detail, "sentinel") || !strings.Contains(detail, "the recipe's name") {
		t.Fatal(detail)
	}
	_, err = requirements("App", "main.pkl")
	refusedWith(t, err, host.ReasonInvalidRequest)
	_, err = requirements("app", "conflict.pkl")
	refusedWith(t, err, host.ReasonInvalidConfig)
	var refusal *host.Error
	if !errors.As(err, &refusal) || len(refusal.Secrets) != 1 || refusal.Secrets[0].Name != "db" || refusal.Secrets[0].Status != host.SecretConflictingGrants {
		t.Fatalf("the conflicting secret is not named: %+v", refusal)
	}
	// A grant that no declaration backs.
	_, err = requirements("app", "undeclared.pkl")
	refusedWith(t, err, host.ReasonInvalidConfig)
	if _, detail := reasonDetail(t, err); !strings.Contains(detail, "is not declared in the recipe's secrets") {
		t.Fatal(detail)
	}
	_, err = requirements("app", "broken.pkl")
	refusedWith(t, err, host.ReasonEvaluationFailed)
}

// While something holds a stack's secrets lock, writing and removing are
// refused at once and change nothing.
func TestSecretWriteWhileLocked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, options := openHost(t)
	grant := host.SecretGrant{Name: "db", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	if err := h.WriteSecret(ctx, "app", grant, []byte("first")); err != nil {
		t.Fatal(err)
	}
	lockCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	state, err := coordination.Open(lockCtx, options.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	release, err := state.LockSecrets("app")
	if err != nil {
		t.Fatal(err)
	}
	refusedWith(t, h.WriteSecret(ctx, "app", grant, []byte("second")), host.ReasonStackBusy)
	_, err = h.RemoveSecret(ctx, "app", "db")
	refusedWith(t, err, host.ReasonStackBusy)
	file := filepath.Join(options.SecretsDir, "app", "db")
	if got, err := os.ReadFile(file); err != nil || string(got) != "first" {
		t.Fatal("changed under the lock", err)
	}
	// Another stack is not held up.
	if err := h.WriteSecret(ctx, "other", grant, []byte("x")); err != nil {
		t.Fatal(err)
	}
	release()
	if err := h.WriteSecret(ctx, "app", grant, []byte("second")); err != nil {
		t.Fatal(err)
	}
}

// One file that cannot be checked does not hide the others.
func TestSecretStatusUnavailable(t *testing.T) {
	t.Parallel()
	_, options := openHost(t)
	if err := os.MkdirAll(options.SecretsDir, 0o711); err != nil {
		t.Fatal(err)
	}
	// No filesystem can look up a name this long.
	options.SecretsDir = filepath.Join(options.SecretsDir, strings.Repeat("n", 300))
	h, err := host.Open(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	got, err := h.SecretStatus(context.Background(), "app", []host.SecretGrant{{Name: "db", Mode: 0o400}, {Name: "api", Mode: 0o440}})
	if err != nil || len(got) != 2 || got[0].Status != host.SecretUnavailable || got[1].Status != host.SecretUnavailable || got[1].Name != "api" {
		t.Fatal(got, err)
	}
}
