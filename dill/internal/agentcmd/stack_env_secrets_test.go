package agentcmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/loader"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

const stackSecret = "SENTINEL-STACK-4be19a7c02d5"

// loadAsStack evaluates a config with exactly the variables the agent would
// give stack's child from its env file.
func loadAsStack(t *testing.T, envs *stackEnvs, stack, variable string) (*config.DillConfig, error) {
	t.Helper()
	dir := t.TempDir()
	pkl := filepath.Join(dir, "compose.pkl")
	body := `output { renderer = new JsonRenderer {} }
config = new Dynamic {
  name = "` + stack + `"
  engine = "docker"
  services = new Mapping { ["app"] = new Dynamic {
    image = "busybox"
    environment = new Mapping { ["TOKEN"] = read("env:` + variable + `") }
  } }
}
`
	if err := os.WriteFile(pkl, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	pairs, err := envs.child(stack, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range pairs {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
		defer os.Unsetenv(k)
	}
	return config.Load(context.Background(), pkl)
}

func TestStackCannotReadAnotherStacksVariable(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	envs := &stackEnvs{stacks: map[string]string{
		"a": writeEnvFile(t, dir, "a.env", "A_TOKEN=a-value\n", 0600),
		"b": writeEnvFile(t, dir, "b.env", "B_TOKEN="+stackSecret+"\n", 0600),
	}}
	if _, err := loadAsStack(t, envs, "b", "B_TOKEN"); err != nil {
		t.Fatal(err)
	}
	_, err := loadAsStack(t, envs, "a", "B_TOKEN")
	if err == nil || !strings.Contains(err.Error(), "B_TOKEN") {
		t.Fatalf("stack a must fail naming the variable: %v", err)
	}
	if strings.Contains(err.Error(), stackSecret) || strings.Contains(err.Error(), "a-value") {
		t.Fatalf("error carries a value: %v", err)
	}
}

// deployedSource is an engine holding exactly what an earlier deploy of a
// config created.
type deployedSource struct{ live *orchestrator.LiveConfig }

func (s deployedSource) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	c := *s.live
	return &c, nil
}
func (s deployedSource) LocalImageID(context.Context, string) (string, error) { return "", nil }
func (s deployedSource) ListStack(context.Context, string) ([]string, error) {
	return []string{"web_app"}, nil
}

func TestStackEnvRotationPlansRecreate(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	p := writeEnvFile(t, dir, "web.env", "TOKEN_VALUE=first\n", 0600)
	envs := &stackEnvs{stacks: map[string]string{"web": p}}
	load := func() *config.DillConfig {
		cfg, err := loadAsStack(t, envs, "web", "TOKEN_VALUE")
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	deployed := load().Services["app"]
	hash, err := config.ServiceConfigHash("web", "app", deployed)
	if err != nil {
		t.Fatal(err)
	}
	engine := deployedSource{&orchestrator.LiveConfig{Image: deployed.Image, Env: deployed.Environment,
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "web", "dill.service": "app", "dill.config-hash": hash}}}
	kind := func() plan.ChangeKind {
		result, err := plan.Compute(context.Background(), load(), engine, "web")
		if err != nil || len(result.Changes) != 1 {
			t.Fatalf("plan: %v %+v", err, result)
		}
		return result.Changes[0].Kind
	}
	if got := kind(); got != plan.KindNoop {
		t.Fatalf("unchanged value: %v", got)
	}
	writeEnvFile(t, dir, "web.env", "TOKEN_VALUE=second\n", 0600)
	if got := kind(); got != plan.KindRecreate {
		t.Fatalf("rotated value: %v", got)
	}
}

type fixedStage string

func (s fixedStage) WithVerifiedEntrypoint(_ context.Context, _, _ string, fn func(string) error) error {
	return fn(string(s))
}

// The child here is real Pkl failing on a mistyped field, so its stderr quotes
// the operator value. Nothing of it may reach a preview, status or error.
func TestStackEnvSecretNeverReachesAgentOutput(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if pkl, err = exec.LookPath(pkl); err != nil {
		t.Fatal(err)
	}
	mistyped := filepath.Join(dir, "mistyped.pkl")
	if err := os.WriteFile(mistyped, []byte("value: Int = read(\"env:TOKEN\")\n"), 0600); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "child")
	if err := os.WriteFile(child, []byte("#!/bin/sh\necho \"$TOKEN\"\nexec \"$DILL_PKL_PATH\" eval '"+mistyped+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(child)
	cmd.Env = []string{"TOKEN=" + stackSecret, "DILL_PKL_PATH=" + pkl}
	if raw, _ := cmd.CombinedOutput(); !strings.Contains(string(raw), "Pkl Error") || !strings.Contains(string(raw), stackSecret) {
		t.Fatalf("fixture must emit a Pkl error quoting the value: %s", raw)
	}

	envs := &stackEnvs{stacks: map[string]string{"web": writeEnvFile(t, dir, "web.env", "TOKEN="+stackSecret+"\n", 0600)}}
	entry, socket := filepath.Join(dir, "compose.pkl"), "unix:///run/example.sock"
	check := func(what, text string) {
		t.Helper()
		if strings.Contains(text, stackSecret) || strings.Contains(text, "Pkl") {
			t.Errorf("%s exposes child output: %s", what, text)
		}
	}
	ctx := ctxWithDeadline(t)
	expected := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "web_web", ID: strings.Repeat("c", 64)}, {Kind: "network", Name: "web", ID: strings.Repeat("d", 64)}}}

	preview := previewEndpoint{fixedStage(entry), cliPreview(child, pkl, socket, "daemon", "/state", envs)}
	body := `{"stageId":"` + strings.Repeat("e", 32) + `","manifestSha256":"` + strings.Repeat("f", 64) + `","stack":"web"}`
	request := httptest.NewRequest("POST", "/v1/deploy/preview", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	preview.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("preview: %d %s", response.Code, response.Body)
	}
	check("preview", response.Body.String())

	status, _ := cliApply(child, pkl, socket, "daemon", "/state", envs)(ctx, entry, "web", operation.Digest("selection"), strings.Repeat("e", 32), operation.Digest("q"), expected)
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	check("status", string(raw))

	_, err = cliPreparedCapture(child, pkl, socket, "qualified-test-daemon", dir, envs)(ctx, entry, "web", expected)
	_, requirementsErr := brokerCLI{exe: child, pkl: pkl, envs: envs}.requirements(ctx, entry, "web")
	for _, err := range []error{err, requirementsErr} {
		if err == nil {
			t.Fatal("expected a failure")
		}
		check("error", err.Error())
	}
}

func TestAgentWarnsOnSharedEnvFileWithStackFiles(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	shared := writeEnvFile(t, dir, "shared.env", "TZ="+stackSecret+"\n", 0600)
	web := writeEnvFile(t, dir, "web.env", "TOKEN="+stackSecret+"\n", 0600)
	for name, tc := range map[string]struct {
		args  []string
		warns int
	}{
		"both":        {[]string{"--https-env-file", shared, "--https-stack-env-file", "web=" + web}, 1},
		"shared only": {[]string{"--https-env-file", shared}, 0},
		"stack only":  {[]string{"--https-stack-env-file", "web=" + web}, 0},
	} {
		var diagnostics strings.Builder
		// Startup fails later for want of HTTPS flags; the warning precedes that.
		_ = serveAgent(append(tc.args, "--https-preview-state", "/state"), nil, &diagnostics, true)
		out := diagnostics.String()
		if strings.Count(out, "warning:") != tc.warns || strings.Contains(out, stackSecret) || strings.Contains(out, dir) {
			t.Errorf("%s: %q", name, out)
		}
	}
}
