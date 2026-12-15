//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/umayr/dill/internal/config"
)

const alphaPreparedImage = "docker.io/library/busybox:1.36"

// Readiness/barrier fixtures must not self-expire or spend the stop deadline
// waiting for PID 1's default signal handling. The test owns explicit cleanup.
const alphaPreparedCommand = "trap 'exit 0' TERM; while true; do sleep 1; done"

func alphaGuardrailEnvironment(t *testing.T) testEnv {
	t.Helper()
	if os.Getenv("DILL_TEST_ALPHA_GUARDRAILS") != "1" {
		t.Skip("requires disposable guardrail qualification opt-in")
	}
	env := integrationEnv(t)
	if !strings.HasPrefix(os.Getenv("DILL_ENGINE_SOCKET"), "unix:///") {
		t.Fatal("guardrail qualification requires explicit pinned local socket")
	}
	return env
}

func writeAlphaPreparedConfig(t *testing.T, cfg, root, engine, stack, image, extra string, other bool, declarations ...string) {
	t.Helper()
	joined := strings.Join(declarations, "\n")
	if !strings.Contains(joined, "volumes {") {
		joined = `volumes { ["data"] {} }` + "\n" + joined
	}
	omitted := ""
	if other {
		omitted = fmt.Sprintf(`["other"] { image = %q; pullPolicy = "never"; command = List("sh", "-c", %q) }`, image, alphaPreparedCommand)
	}
	body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  %s
  services {
    ["app"] {
      image = %q
      pullPolicy = "never"
      command = List("sh", "-c", %q)
      %s
    }
    %s
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, engine, joined, image, alphaPreparedCommand, extra, omitted)
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func alphaPrepareVolumeImage(t *testing.T, engine, baseImage, stack, image string) string {
	t.Helper()
	seed := stack + "-image-seed"
	// Every intended unlabeled object has a known unique cleanup scope BEFORE
	// its first write. LIFO removes the seed before the image, even on failure.
	t.Cleanup(func() { alphaCleanupResource(t, engine, "image", image) })
	t.Cleanup(func() { alphaCleanupResource(t, engine, "container", seed) })
	runEngine(t, engine, "create", "--name", seed, baseImage, "true")
	runEngine(t, engine, "commit", "--change", `VOLUME ["/hidden"]`, seed, image)
	id := runEngine(t, engine, "image", "inspect", "--format", "{{.Id}}", image)
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(id) {
		t.Fatal("negative fixture did not produce a known immutable image identity")
	}
	runEngine(t, engine, "rm", seed)
	return id
}

func evaluateAlphaFixture(t *testing.T, cfg string) {
	t.Helper()
	pkl := os.Getenv("DILL_PKL_PATH")
	if pkl == "" {
		pkl = "pkl"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, pkl, "eval", cfg).Output()
	if err != nil {
		t.Fatal("synthetic profile fixture failed Pkl evaluation; policy rejection was not exercised")
	}
	var document struct {
		Config *config.DillConfig `json:"config"`
	}
	// Bind declarations as the loader does before validating at runtime.
	if json.Unmarshal(data, &document) != nil || document.Config == nil ||
		config.BindVolumes(document.Config) != nil || config.BindNetworks(document.Config) != nil ||
		config.BindNetworkOwners(document.Config) != nil || config.ValidateRuntime(document.Config) != nil {
		t.Fatal("synthetic profile fixture failed ordinary runtime validation; policy rejection was not exercised")
	}
}

func assertAlphaSecretBoundary(t *testing.T, result alphaOperationResult) {
	t.Helper()
	if result.Outcome != "failed" || result.Effects != "none" || len(result.Errors) != 1 || result.Errors[0].Code != "SECRET_UNAVAILABLE" || result.Errors[0].Message != "Secret configuration or source unavailable." {
		t.Fatal("valid synthetic secret request did not reach the deliberate secret-unavailable boundary")
	}
}

func TestAlphaGuardrailFixtureEvaluation(t *testing.T) {
	root := repoRoot(t)
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	for _, extra := range []string{
		`mounts { new VolumeMount { volume = "data"; target = "/data" } }`,
		`mounts { new TmpfsMount { target = "/data" } }`,
		`mounts { new VolumeMount { volume = "external"; target = "/data" } }`,
		`mounts { new VolumeMount { volume = "named"; target = "/data" } }`,
		`secrets { new { name = "synthetic"; target = "/run/secrets/synthetic" } }`,
	} {
		declarations := `volumes { ["data"] {}; ["external"] { ownership = "external"; name = "synthetic-external" }; ["named"] { name = "synthetic-explicit" } }`
		if strings.HasPrefix(extra, "secrets {") {
			declarations = `secrets { new { name = "synthetic" } }`
		}
		writeAlphaPreparedConfig(t, cfg, root, "docker", "synthetic-offline", alphaPreparedImage, extra, false, declarations)
		evaluateAlphaFixture(t, cfg)
	}
	// Independently author a valid secret request, not an evaluator failure.
	writeAlphaPreparedConfig(t, cfg, root, "docker", "synthetic-offline", alphaPreparedImage, `secrets { new { name = "synthetic"; target = "/run/secrets/synthetic" } }`, false, `secrets { new { name = "synthetic" } }`)
	evaluateAlphaFixture(t, cfg)
	// A regular file is deliberately NOT an engine socket: no live engine needed.
	socket := filepath.Join(t.TempDir(), "not-a-socket")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, dillBinary(t, root), "operation", "up", "--contract", "dill.operation/1", "--engine", "docker", "--engine-socket", "unix://"+filepath.ToSlash(socket), "-p", "synthetic-offline", "-f", cfg)
	data, err := cmd.Output()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 1 {
		t.Fatal("synthetic secret boundary returned wrong process outcome")
	}
	result, err := decodeAlphaOperation(data)
	if err != nil {
		t.Fatal(err)
	}
	assertAlphaSecretBoundary(t, result)
}

// Selected stable inspect fields avoid moving healthcheck timestamps. All raw
// inspect data stays in memory in this exclusively synthetic fixture.
func alphaResourceSnapshot(t *testing.T, engine string) string {
	t.Helper()
	rows := []string{}
	for _, resource := range []struct {
		kind, list string
	}{
		{"container", "ps"}, {"network", "network"}, {"volume", "volume"}, {"image", "images"},
	} {
		var output string
		switch resource.kind {
		case "container":
			output = runEngine(t, engine, "ps", "-aq", "--no-trunc")
		case "image":
			output = runEngine(t, engine, "images", "-q", "--no-trunc")
		default:
			output = runEngine(t, engine, resource.list, "ls", "-q")
		}
		ids := strings.Fields(output)
		sort.Strings(ids)
		for _, id := range ids {
			args := []string{resource.kind, "inspect", id}
			if resource.kind == "container" {
				args = []string{"inspect", "--format", "{{.Id}}|{{.State.Status}}|{{json .Config.Labels}}|{{json .Mounts}}", id}
			}
			rows = append(rows, resource.kind+"|"+id+"|"+runEngine(t, engine, args...))
		}
	}
	sort.Strings(rows)
	return strings.Join(rows, "\n")
}

func TestAlphaNoPruneBothEngines(t *testing.T) {
	env := alphaGuardrailEnvironment(t)
	root, bin := repoRoot(t), dillBinary(t, repoRoot(t))
	stack := fmt.Sprintf("dill-alpha-no-prune-%s-%d", env.engine, time.Now().UnixNano())
	t.Cleanup(func() { alphaVerifyScopedCleanup(t, env.engine, stack) })
	cfg := filepath.Join(t.TempDir(), "compose.pkl")
	// Preparation is separate from the pull-never operations under test.
	runEngine(t, env.engine, "pull", alphaPreparedImage)
	writeAlphaPreparedConfig(t, cfg, root, env.engine, stack, alphaPreparedImage, "", true)
	cleanupStack(t, bin, cfg, stack)
	// Deliberately isolated legacy CLI: NO coordination or alpha-disposable flags.
	// Qualified mode forbids orphans; its rejection cannot stand in for this
	// actual successful omitted-service preservation case.
	runDill(t, true, bin, "--engine", env.engine, "--engine-socket", os.Getenv("DILL_ENGINE_SOCKET"), "-p", stack, "-f", cfg, "up", "--no-prune")
	before := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}|{{.State.Status}}", stack+"_other")
	if !strings.HasSuffix(before, "|running") {
		t.Fatal("no-prune preparation did not establish a running omitted service")
	}
	writeAlphaPreparedConfig(t, cfg, root, env.engine, stack, alphaPreparedImage, "", false)
	runDill(t, true, bin, "--engine", env.engine, "--engine-socket", os.Getenv("DILL_ENGINE_SOCKET"), "-p", stack, "-f", cfg, "up", "--no-prune")
	if after := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}|{{.State.Status}}", stack+"_other"); after != before {
		t.Fatal("explicit no-prune changed omitted service identity/state")
	}
}
