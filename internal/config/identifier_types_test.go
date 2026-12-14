package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestIdentifierTypesActualPkl checks the Pkl constraints on names, images,
// users, environment keys, arguments and secrets: each value below is rejected
// during evaluation, and the valid forms still load.
func TestIdentifierTypesActualPkl(t *testing.T) {
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(body string) (*DillConfig, error) {
		path := filepath.Join(t.TempDir(), "compose.pkl")
		src := fmt.Sprintf("amends \"file://%s\"\nconfig {\n%s\n}\n", schema, body)
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}

	cfg, err := load(`
  name = "lab.stack-1"
  volumes { ["data"] { name = "lab_data"; driver = "local"; driverOptions { ["type"] = "none" }; labels { ["team"] = "a" } } }
  jobs { ["migrate"] { image = "ghcr.io/org/app@sha256:` + strings.Repeat("a", 64) + `"; command = List("migrate", ""); user = "1000:1000"; environment { ["APP.MODE"] = "x" } } }
  services {
    ["db"] { image = "postgres:16" }
    ["web"] {
      image = "nginx:1.27"
      containerName = "web-1"
      user = "nginx"
      environment { ["A_B"] = "x=y" }
      labels { ["com.example/role"] = "web" }
      entrypoint = List("/bin/sh", "-c")
      command = List("")
      networkOwner = "db"
    }
  }`)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if cfg.Services["web"].ContainerName != "web-1" || cfg.Services["web"].User != "nginx" {
		t.Fatalf("unexpected decode: %+v", cfg.Services["web"])
	}

	for name, body := range map[string]string{
		"empty stack name":        `name = ""; services { ["s"] { image = "x" } }`,
		"bad service key":         `services { ["bad key"] { image = "x" } }`,
		"bad job key":             `jobs { ["-j"] { image = "x"; command = List("x") } }; services { ["s"] { image = "x" } }`,
		"bad volume key":          `volumes { [".v"] {} }; services { ["s"] { image = "x" } }`,
		"image with space":        `services { ["s"] { image = "nginx latest" } }`,
		"empty image":             `services { ["s"] { image = "" } }`,
		"one-char container name": `services { ["s"] { image = "x"; containerName = "a" } }`,
		"user with two colons":    `services { ["s"] { image = "x"; user = "a:b:c" } }`,
		"user with space":         `services { ["s"] { image = "x"; user = "a b" } }`,
		"env key with equals":     `services { ["s"] { image = "x"; environment { ["A=B"] = "x" } } }`,
		"empty env key":           `services { ["s"] { image = "x"; environment { [""] = "x" } } }`,
		"empty label key":         `services { ["s"] { image = "x"; labels { [""] = "x" } } }`,
		"empty entrypoint":        `services { ["s"] { image = "x"; entrypoint = List() } }`,
		"blank executable":        `services { ["s"] { image = "x"; entrypoint = List("") } }`,
		"empty command":           `services { ["s"] { image = "x"; command = List() } }`,
		"NUL in argument":         `services { ["s"] { image = "x"; command = List("a\u{0}b") } }`,
		"NUL in health argv":      `services { ["s"] { image = "x"; healthcheck { test = new ExecTest { argv { "a\u{0}b" } } } } }`,
		"bad networkOwner":        `services { ["s"] { image = "x"; networkOwner = "a b" } }`,
		"job blank command":       `jobs { ["j"] { image = "x"; command = List(" ") } }; services { ["s"] { image = "x" } }`,
		"job empty command":       `jobs { ["j"] { image = "x"; command = List() } }; services { ["s"] { image = "x" } }`,
		"network named default":   `networks { new Network { name = "default" } }; services { ["s"] { image = "x" } }`,
		"reserved engine name":    `networks { new Network { name = "n"; engineName = "host" } }; services { ["s"] { image = "x" } }`,
		"duplicate alias":         `networks { new Network { name = "n" } }; services { ["s"] { image = "x"; networks { new NetworkAttachment { network = "n"; aliases { "a"; "a" } } } } }`,
		"one-char volume name":    `volumes { ["v"] { name = "v" } }; services { ["s"] { image = "x" } }`,
		"blank volume driver":     `volumes { ["v"] { driver = " " } }; services { ["s"] { image = "x" } }`,
		"bad secret name":         `secrets { new SecretRequirement { name = "Bad" } }; services { ["s"] { image = "x" } }`,
		"duplicate secret":        `secrets { new SecretRequirement { name = "a" }; new SecretRequirement { name = "a" } }; services { ["s"] { image = "x" } }`,
		"secret outside /run":     `services { ["s"] { image = "x"; secrets { new SecretGrant { name = "a"; target = "/etc/a" } } } }`,
		"secret mode 0644":        `services { ["s"] { image = "x"; secrets { new SecretGrant { name = "a"; target = "/run/secrets/a"; mode = 0o644 } } } }`,
		"negative secret uid":     `services { ["s"] { image = "x"; secrets { new SecretGrant { name = "a"; target = "/run/secrets/a"; uid = -1 } } } }`,
		"duplicate secret grant":  `services { ["s"] { image = "x"; secrets { new SecretGrant { name = "a"; target = "/run/secrets/a" }; new SecretGrant { name = "a"; target = "/run/secrets/b" } } } }`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(body)
			var evaluator *EvaluatorError
			if err == nil {
				t.Fatal("accepted; want a Pkl evaluation error")
			}
			if !errors.As(err, &evaluator) {
				t.Fatalf("error = %v; want a Pkl evaluation error", err)
			}
			if msg := err.Error(); !strings.Contains(msg, "constraint") && !strings.Contains(msg, "Expected value of type") {
				t.Fatalf("failed for another reason: %v", err)
			}
		})
	}
}
