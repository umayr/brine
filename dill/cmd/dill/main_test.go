package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

func TestValidateFormatRejectsUnknownValue(t *testing.T) {
	t.Parallel()
	err := validateFormat("xml", "text", "json")
	if _, ok := errors.AsType[usageError](err); !ok {
		t.Fatalf("validateFormat returned %T, want usageError", err)
	}
}

func TestValidateJSONFailureReturnsError(t *testing.T) {
	out, _, err := captureCommand(t, "", func() error {
		return runValidate(context.Background(), commandOptions{ConfigFile: "missing-validation-test.pkl"}, []string{"--format", "json"})
	})
	if err == nil {
		t.Fatal("invalid config returned success")
	}
	var result struct {
		Valid bool   `json:"valid"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Valid || result.Error == "" {
		t.Fatalf("invalid JSON result %q: %+v, %v", out, result, err)
	}
}

func TestJSONUsageFailures(t *testing.T) {
	for _, command := range []string{"validate", "plan", "diff"} {
		for _, args := range [][]string{{"--format", "json", "unexpected"}, {"--format", "json", "--unknown"}} {
			t.Run(command+"/"+args[len(args)-1], func(t *testing.T) {
				out, _, err := captureCommand(t, "", func() error {
					return run(append([]string{command}, args...))
				})
				var result map[string]any
				if err == nil || exitCodeFor(err) != 2 || json.Unmarshal([]byte(out), &result) != nil || result["kind"] != "invalid_input" || result["error"] == "" || result["error"] == nil {
					t.Fatalf("err=%v output=%q", err, out)
				}
			})
		}
	}
}

func TestValidateOperationEarlyFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		outcome string
		exit    int
	}{
		{"usage", []string{"--format", "operation-v1", "unexpected"}, "invalid_input", 2},
		{"env-file", []string{"--format", "operation-v1", "--env-file", "/nonexistent/dill-test.env"}, "failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := captureCommand(t, "", func() error {
				return runValidate(context.Background(), commandOptions{}, tc.args)
			})
			var result struct {
				Version       string `json:"version"`
				Operation     string `json:"operation"`
				Outcome       string `json:"outcome"`
				EngineEffects string `json:"engineEffects"`
				Stack         string `json:"stack"`
			}
			if err == nil || exitCodeFor(err) != tc.exit || json.Unmarshal([]byte(out), &result) != nil || result.Version != "dill.validate/1" || result.Operation != "validate" || result.Outcome != tc.outcome || result.EngineEffects != "none" || result.Stack != "" {
				t.Fatalf("err=%v exit=%d output=%q", err, exitCodeFor(err), out)
			}
		})
	}
}

func TestPlanJSONOperationalFailure(t *testing.T) {
	unsetEngineSocket(t)
	oldLoader, oldEngine := configLoader, engineFactory
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) { return testConfig(), nil }
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		return nil, errors.New("engine unavailable")
	}
	defer func() { configLoader, engineFactory = oldLoader, oldEngine }()
	for _, name := range []string{"plan", "diff"} {
		out, _, err := captureCommand(t, "", func() error { return run([]string{name, "--format", "json"}) })
		var result map[string]any
		if err == nil || exitCodeFor(err) != 1 || json.Unmarshal([]byte(out), &result) != nil || result["kind"] != "operational_failure" {
			t.Fatalf("%s: err=%v output=%q", name, err, out)
		}
	}
}

func TestDoctorJSONReportsFailure(t *testing.T) {
	unsetEngineSocket(t)
	oldLoader, oldEngine := configLoader, engineFactory
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) { return nil, errors.New("bad config") }
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return newFakeEngine(), nil }
	defer func() { configLoader, engineFactory = oldLoader, oldEngine }()
	out, _, err := captureCommand(t, "", func() error {
		return runDoctor(context.Background(), commandOptions{ConfigFile: "missing"}, []string{"--format", "json"})
	})
	var checks []struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	if !errors.Is(err, errDoctorFoundIssues) || json.Unmarshal([]byte(out), &checks) != nil {
		t.Fatalf("err=%v output=%q", err, out)
	}
	found := false
	for _, check := range checks {
		if check.Name == "config" && !check.OK {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing failed config check: %s", out)
	}
}

func TestSelectServicesRejectsUnknownService(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{"web": {Image: "nginx"}}
	_, err := selectServices(services, []string{"missing"}, false)
	if _, ok := errors.AsType[usageError](err); !ok {
		t.Fatalf("selectServices returned %T, want usageError", err)
	}
}

func TestSelectServicesIncludesDependencies(t *testing.T) {
	t.Parallel()
	services := map[string]*config.Service{
		"web": {Image: "nginx", DependsOn: []string{"db"}},
		"db":  {Image: "postgres"},
	}
	got, err := selectServices(services, []string{"web"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["web"]; !ok {
		t.Fatal("selected services missing web")
	}
	if _, ok := got["db"]; !ok {
		t.Fatal("selected services missing dependency db")
	}
}

func TestRunPlanRejectsUnknownFormatBeforeLoadingConfig(t *testing.T) {
	t.Parallel()
	opts := commandOptions{ConfigFile: "does-not-exist.pkl"}
	err := runPlan(context.Background(), opts, []string{"--format", "xml"})
	if _, ok := errors.AsType[usageError](err); !ok {
		t.Fatalf("runPlan returned %T, want usageError", err)
	}
}

func TestRunImagesRejectsUnexpectedArgs(t *testing.T) {
	t.Parallel()
	opts := commandOptions{ConfigFile: "does-not-exist.pkl"}
	err := runImages(context.Background(), opts, []string{"web"})
	if _, ok := errors.AsType[usageError](err); !ok {
		t.Fatalf("runImages returned %T, want usageError", err)
	}
}

func TestDiffReturnsSuccessWhenChangesExist(t *testing.T) {
	fake := newFakeEngine()
	withTestRuntime(t, fake, testConfig(), func() {
		_, _, err := captureCommand(t, "", func() error {
			return run([]string{"diff", "--format", "json"})
		})
		if err != nil {
			t.Fatalf("diff returned error: %v", err)
		}
	})
}

func TestRmPromptsAndAbortsByDefault(t *testing.T) {
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, fake, testConfig(), func() {
		_, stderr, err := captureCommand(t, "n\n", func() error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, nil)
		})
		if err != nil {
			t.Fatalf("rm returned error: %v", err)
		}
		if len(fake.removed) != 0 {
			t.Fatalf("rm removed containers after negative confirmation: %v", fake.removed)
		}
		if !strings.Contains(stderr, "Continue?") || !strings.Contains(stderr, "aborted") {
			t.Fatalf("rm prompt stderr = %q", stderr)
		}
	})
}

func TestRmEmptyStackReturnsOutputWriteError(t *testing.T) {
	fake := newFakeEngine()
	withTestRuntime(t, fake, testConfig(), func() {
		rm := func(args ...string) error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, args)
		}
		out, _, err := captureCommand(t, "", func() error { return rm() })
		if err != nil || out != "no containers found for stack app\n" {
			t.Fatalf("unexpected output: %q, error=%v", out, err)
		}

		closed, err := os.CreateTemp(t.TempDir(), "stdout-*")
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = closed
		defer func() { os.Stdout = stdout }()

		if err := rm("--quiet"); err != nil {
			t.Fatalf("quiet rm returned %v with closed stdout", err)
		}
		err = rm()
		if len(fake.removed) != 0 {
			t.Fatalf("empty rm removed containers: %v", fake.removed)
		}
		if !errors.Is(err, os.ErrClosed) || exitCodeFor(err) != 1 {
			t.Fatalf("want closed-writer error and exit 1, got %v (exit %d)", err, exitCodeFor(err))
		}
	})
}

func TestRmDryRunReturnsPreviewWriteError(t *testing.T) {
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, fake, testConfig(), func() {
		runDry := func() error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, []string{"--dry-run"})
		}
		out, _, err := captureCommand(t, "", runDry)
		if err != nil || out != "would remove app_web\n" {
			t.Fatalf("unexpected preview: output=%q error=%v", out, err)
		}
		closed, err := os.CreateTemp(t.TempDir(), "stdout-*")
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = closed
		defer func() { os.Stdout = stdout }()

		err = runDry()
		if len(fake.removed) != 0 {
			t.Fatalf("dry-run removed containers: %v", fake.removed)
		}
		if !errors.Is(err, os.ErrClosed) || exitCodeFor(err) != 1 {
			t.Fatalf("want closed-writer error and exit 1, got %v (exit %d)", err, exitCodeFor(err))
		}
	})
}

func TestRmRunningSkipReturnsOutputErrorAndContinues(t *testing.T) {
	cfg := testConfig()
	cfg.Services["worker"] = &config.Service{Image: "busybox"}
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "running"}
	fake.statuses["app_worker"] = &orchestrator.ContainerStatus{Name: "app_worker", State: "exited"}
	withTestRuntime(t, fake, cfg, func() {
		rm := func(services ...string) error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, append([]string{"--yes"}, services...))
		}
		out, _, err := captureCommand(t, "", func() error { return rm("web") })
		if err != nil || out != "skipping running container app_web\n" || len(fake.removed) != 0 {
			t.Fatalf("unexpected skip: output=%q error=%v removed=%v", out, err, fake.removed)
		}

		closed, err := os.CreateTemp(t.TempDir(), "stdout-*")
		if err != nil {
			t.Fatal(err)
		}
		if err := closed.Close(); err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = closed
		defer func() { os.Stdout = stdout }()

		err = rm("web", "worker")
		if len(fake.removed) != 1 || fake.removed[0] != "app_worker" {
			t.Fatalf("expected only the later stopped container to be removed, got %v", fake.removed)
		}
		if !errors.Is(err, os.ErrClosed) || exitCodeFor(err) != 1 {
			t.Fatalf("want closed-writer error and exit 1, got %v (exit %d)", err, exitCodeFor(err))
		}
	})
}

// startedEngine has a container that runs once it was reviewed.
type startedEngine struct {
	*fakeEngine
	read bool
}

func (e *startedEngine) ServiceStatus(ctx context.Context, name string) (*orchestrator.ContainerStatus, error) {
	if e.read {
		return &orchestrator.ContainerStatus{Name: name, State: "running"}, nil
	}
	e.read = true
	return e.fakeEngine.ServiceStatus(ctx, name)
}

func TestRmLeavesAContainerStartedAtThePrompt(t *testing.T) {
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, &startedEngine{fakeEngine: fake}, testConfig(), func() {
		out, _, err := captureCommand(t, "y\n", func() error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, nil)
		})
		if err != nil || len(fake.removed) != 0 || !strings.Contains(out, "running, so rm leaves it") {
			t.Fatal(err, fake.removed, out)
		}
	})
}

func TestRmYesSkipsPrompt(t *testing.T) {
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, fake, testConfig(), func() {
		_, stderr, err := captureCommand(t, "", func() error {
			return runRm(context.Background(), commandOptions{ConfigFile: "compose.pkl", Yes: true}, nil)
		})
		if err != nil {
			t.Fatalf("rm returned error: %v", err)
		}
		if len(fake.removed) != 1 || fake.removed[0] != "app_web" {
			t.Fatalf("rm removed = %v, want app_web", fake.removed)
		}
		if strings.Contains(stderr, "Continue?") {
			t.Fatalf("rm prompted despite --yes: %q", stderr)
		}
	})
}

func TestTeardownPromptsAndAbortsByDefault(t *testing.T) {
	fake := newFakeEngine()
	fake.statuses["app_web"] = &orchestrator.ContainerStatus{Name: "app_web", State: "exited"}
	withTestRuntime(t, fake, testConfig(), func() {
		_, stderr, err := captureCommand(t, "no\n", func() error {
			return runTeardown(context.Background(), commandOptions{ConfigFile: "compose.pkl"}, nil)
		})
		if err != nil {
			t.Fatalf("teardown returned error: %v", err)
		}
		if len(fake.removed) != 0 {
			t.Fatalf("teardown mutated after negative confirmation: removed=%v", fake.removed)
		}
		if !strings.Contains(stderr, "Continue?") || !strings.Contains(stderr, "aborted") {
			t.Fatalf("teardown prompt stderr = %q", stderr)
		}
	})
}

func TestInitReportsConfirmationWriteErrorAfterCreation(t *testing.T) {
	closed, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = closed
	defer func() { os.Stdout = stdout }()

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "confirmation"},
		{name: "quiet", args: []string{"--quiet"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/compose.pkl"
			err := runInit(commandOptions{ConfigFile: path}, tc.args)
			got, readErr := os.ReadFile(path)
			if readErr != nil || string(got) != starter() {
				t.Fatalf("starter file not created as expected: read error=%v, init error=%v", readErr, err)
			}
			if tc.args != nil {
				if err != nil {
					t.Fatalf("quiet init returned %v", err)
				}
				return
			}
			if !errors.Is(err, os.ErrClosed) || exitCodeFor(err) != 1 ||
				!strings.Contains(err.Error(), "creation completed, but writing confirmation failed") {
				t.Fatalf("want confirmation write error after creation and exit 1, got %v (exit %d)", err, exitCodeFor(err))
			}
		})
	}
}

func TestInitDryRunDoesNotWriteFile(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/compose.pkl"
	stdout, _, err := captureCommand(t, "", func() error {
		return runInit(commandOptions{ConfigFile: path, DryRun: true}, nil)
	})
	if err != nil {
		t.Fatalf("init --dry-run returned error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("init --dry-run created file or stat failed: %v", err)
	}
	if want := fmt.Sprintf("would create %s\n", path); stdout != want {
		t.Fatalf("init --dry-run stdout = %q, want %q", stdout, want)
	}
}

func TestInitDryRunReturnsWriteError(t *testing.T) {
	closed, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = closed
	defer func() { os.Stdout = stdout }()

	path := t.TempDir() + "/compose.pkl"
	err = runInit(commandOptions{ConfigFile: path}, []string{"--dry-run"})
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("init --dry-run created file or stat failed: %v", statErr)
	}
	if !errors.Is(err, os.ErrClosed) || exitCodeFor(err) != 1 {
		t.Fatalf("want closed-writer error and exit 1, got %v (exit %d)", err, exitCodeFor(err))
	}
}

func TestExitCodeFor(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, 0},
		{"usage", usageError{"unknown command"}, 2},
		{"wrapped usage", fmt.Errorf("wrap: %w", usageError{"bad flag"}), 2},
		{"plan drift", errPlanHasChanges, 1},
		{"doctor issues", errDoctorFoundIssues, 1},
		{"operational", errors.New("boom"), 1},
	}
	for _, c := range cases {
		if got := exitCodeFor(c.err); got != c.want {
			t.Errorf("%s: exitCodeFor = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestLogsFIsConfigFileNotFollow(t *testing.T) {
	unsetEngineSocket(t)
	fake := newFakeEngine()
	var loaded string
	oldEngineFactory := engineFactory
	oldConfigLoader := configLoader
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) { return fake, nil }
	configLoader = func(_ context.Context, path string, _ bool) (*config.DillConfig, error) {
		loaded = path
		return testConfig(), nil
	}
	t.Cleanup(func() {
		engineFactory = oldEngineFactory
		configLoader = oldConfigLoader
	})

	if _, _, err := captureCommand(t, "", func() error {
		return run([]string{"logs", "-f", "custom.pkl"})
	}); err != nil {
		t.Fatalf("logs -f returned error: %v", err)
	}
	if loaded != "custom.pkl" {
		t.Fatalf("config loader received %q, want %q", loaded, "custom.pkl")
	}

	// --follow must parse as a bool flag without consuming the next token.
	if _, _, err := captureCommand(t, "", func() error {
		return run([]string{"logs", "--follow"})
	}); err != nil {
		t.Fatalf("logs --follow returned error: %v", err)
	}
}

func testConfig() *config.DillConfig {
	return &config.DillConfig{
		Name:   "app",
		Engine: "docker",
		Services: map[string]*config.Service{
			"web": {Image: "busybox"},
		},
	}
}

func withTestRuntime(t *testing.T, engine orchestrator.Engine, cfg *config.DillConfig, fn func()) {
	unsetEngineSocket(t)
	t.Helper()
	oldEngineFactory := engineFactory
	oldConfigLoader := configLoader
	engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
		return engine, nil
	}
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		return cfg, nil
	}
	t.Cleanup(func() {
		engineFactory = oldEngineFactory
		configLoader = oldConfigLoader
	})
	fn()
}

func captureCommand(t *testing.T, stdin string, fn func() error) (string, string, error) {
	t.Helper()
	oldStdout, oldStderr, oldStdin := os.Stdout, os.Stderr, os.Stdin
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(inW, stdin); err != nil {
		t.Fatal(err)
	}
	inW.Close()
	os.Stdout, os.Stderr, os.Stdin = outW, errW, inR
	runErr := fn()
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr, os.Stdin = oldStdout, oldStderr, oldStdin
	var stdout, stderr bytes.Buffer
	if _, err := io.Copy(&stdout, outR); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(&stderr, errR); err != nil {
		t.Fatal(err)
	}
	return stdout.String(), stderr.String(), runErr
}

type fakeEngine struct {
	enginetest.Empty
	statuses map[string]*orchestrator.ContainerStatus
	removed  []string
	pulled   []string
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{statuses: make(map[string]*orchestrator.ContainerStatus)}
}

func (f *fakeEngine) PullImage(_ context.Context, image string, _ orchestrator.PullOptions, _ io.Writer) error {
	f.pulled = append(f.pulled, image)
	return nil
}
func (f *fakeEngine) ImageExists(context.Context, string, string) (bool, error)    { return false, nil }
func (f *fakeEngine) ImageHealthTest(context.Context, string) ([]string, error)    { return nil, nil }
func (f *fakeEngine) LocalImageID(context.Context, string, string) (string, error) { return "", nil }
func (f *fakeEngine) EnsureVolume(context.Context, string, string) error           { return nil }
func (f *fakeEngine) ListStackVolumes(context.Context, string) ([]string, error) {
	return nil, nil
}
func (f *fakeEngine) StartService(context.Context, string, *config.Service, string, orchestrator.StartOptions) (string, error) {
	return "id", nil
}
func (f *fakeEngine) StopService(context.Context, string) error { return nil }
func (f *fakeEngine) StartExisting(context.Context, string) error {
	return nil
}
func (f *fakeEngine) RemoveService(_ context.Context, name string) error {
	f.removed = append(f.removed, name)
	delete(f.statuses, name)
	return nil
}
func (f *fakeEngine) IsReady(context.Context, string, bool) (bool, error) { return true, nil }
func (f *fakeEngine) ServiceStatus(_ context.Context, name string) (*orchestrator.ContainerStatus, error) {
	cs, ok := f.statuses[name]
	if !ok {
		return nil, orchestrator.ErrNotFound
	}
	return cs, nil
}
func (f *fakeEngine) Logs(context.Context, string, orchestrator.LogOptions, io.Writer) error {
	return nil
}
func (f *fakeEngine) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	if _, ok := f.statuses[name]; !ok {
		return nil, orchestrator.ErrNotFound
	}
	return &orchestrator.LiveConfig{ID: name, SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "app", "dill.service": strings.TrimPrefix(name, "app_")}}, nil
}
func (f *fakeEngine) ListStack(context.Context, string) ([]string, error) {
	names := make([]string, 0, len(f.statuses))
	for name := range f.statuses {
		names = append(names, name)
	}
	return names, nil
}
func (f *fakeEngine) ListStacks(context.Context) ([]orchestrator.StackStatus, error) {
	return []orchestrator.StackStatus{{Name: "app", Engine: "docker", Containers: len(f.statuses)}}, nil
}
func (f *fakeEngine) EnsureNetwork(context.Context, string) error     { return nil }
func (f *fakeEngine) RemoveImage(context.Context, string, bool) error { return nil }
func (f *fakeEngine) Close() error                                    { return nil }

func (*fakeEngine) ProbeService(context.Context, string, *config.Service, string, orchestrator.StartOptions) error {
	return nil
}
func (*fakeEngine) RemoveProbes(context.Context, string) error { return nil }
