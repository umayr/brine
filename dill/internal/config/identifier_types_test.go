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
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(body string) (*DillConfig, error) {
		path := filepath.Join(t.TempDir(), "compose.pkl")
		src := fmt.Sprintf("amends \"file://%s\"\n%s\n", schema, body)
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}

	cfg, err := load(`
  name = "lab.stack-1"
  volumes { ["data"] { engineName = "lab_data"; driver = "local"; driverOptions { ["type"] = "none" }; labels { ["team"] = "a" } } }
  jobs { ["migrate"] { image = "ghcr.io/org/app@sha256:` + strings.Repeat("a", 64) + `"; command { "migrate"; "" }; user = "1000:1000"; environment { ["APP.MODE"] = "x" } } }
  services {
    ["db"] { image = "postgres:16" }
    ["web"] {
      image = "nginx:1.27"
      containerName = "web-1"
      user = "nginx"
      environment { ["A_B"] = "x=y" }
      labels { ["com.example/role"] = "web" }
      entrypoint { "/bin/sh"; "-c" }
      command { "" }
      network { service = "db" }
    }
  }`)
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if cfg.Services["web"].ContainerName != "web-1" || cfg.Services["web"].User != "nginx" {
		t.Fatalf("unexpected decode: %+v", cfg.Services["web"])
	}

	for name, body := range map[string]string{
		"empty stack name":        `name = ""; services { ["s"] { image = "x"; restart = "no" } }`,
		"bad service key":         `services { ["bad key"] { image = "x"; restart = "no" } }`,
		"bad job key":             `jobs { ["-j"] { image = "x"; command { "x" } } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"bad volume key":          `volumes { [".v"] {} }; services { ["s"] { image = "x"; restart = "no" } }`,
		"image with space":        `services { ["s"] { image = "nginx latest"; restart = "no" } }`,
		"empty image":             `services { ["s"] { image = ""; restart = "no" } }`,
		"one-char container name": `services { ["s"] { image = "x"; restart = "no"; containerName = "a" } }`,
		"user with two colons":    `services { ["s"] { image = "x"; restart = "no"; user = "a:b:c" } }`,
		"user with space":         `services { ["s"] { image = "x"; restart = "no"; user = "a b" } }`,
		"env key with equals":     `services { ["s"] { image = "x"; restart = "no"; environment { ["A=B"] = "x" } } }`,
		"empty env key":           `services { ["s"] { image = "x"; restart = "no"; environment { [""] = "x" } } }`,
		"empty label key":         `services { ["s"] { image = "x"; restart = "no"; labels { [""] = "x" } } }`,
		"empty entrypoint":        `services { ["s"] { image = "x"; restart = "no"; entrypoint {} } }`,
		"blank executable":        `services { ["s"] { image = "x"; restart = "no"; entrypoint { "" } } }`,
		"empty command":           `services { ["s"] { image = "x"; restart = "no"; command {} } }`,
		"NUL in argument":         `services { ["s"] { image = "x"; restart = "no"; command { "a\u{0}b" } } }`,
		"NUL in health argv":      `services { ["s"] { image = "x"; restart = "no"; healthcheck { test { "a\u{0}b" }; interval = null; timeout = null; retries = null; startPeriod = null } } }`,
		"bad networkOwner":        `services { ["s"] { image = "x"; restart = "no"; network { service = "a b" } } }`,
		"job blank command":       `jobs { ["j"] { image = "x"; command { " " } } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"job empty command":       `jobs { ["j"] { image = "x"; command {} } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"network named default":   `networks { ["default"] {} }; services { ["s"] { image = "x"; restart = "no" } }`,
		"reserved engine name":    `networks { ["n"] { engineName = "host" } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"duplicate alias":         `networks { ["n"] {} }; services { ["s"] { image = "x"; restart = "no"; networks { ["n"] { aliases { "a"; "a" } } } } }`,
		"one-char volume name":    `volumes { ["v"] { engineName = "v" } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"blank volume driver":     `volumes { ["v"] { driver = " " } }; services { ["s"] { image = "x"; restart = "no" } }`,
		"bad secret name":         `secrets { "Bad" }; services { ["s"] { image = "x"; restart = "no" } }`,
		"duplicate secret":        `secrets { "a"; "a" }; services { ["s"] { image = "x"; restart = "no" } }`,
		"secret outside /run":     `services { ["s"] { image = "x"; restart = "no"; secrets { ["a"] { target = "/etc/a" } } } }`,
		"secret mode 0644":        `services { ["s"] { image = "x"; restart = "no"; secrets { ["a"] { mode = 0o644 } } } }`,
		"negative secret uid":     `services { ["s"] { image = "x"; restart = "no"; secrets { ["a"] { uid = -1 } } } }`,
		"duplicate secret grant":  `services { ["s"] { image = "x"; restart = "no"; secrets { ["a"] {}; ["a"] { target = "/run/secrets/b" } } } }`,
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
			if msg := err.Error(); !strings.Contains(msg, "\nat dill#") && !strings.Contains(msg, "Duplicate definition") {
				t.Fatalf("failed for another reason: %v", err)
			}
		})
	}
}
