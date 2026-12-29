package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// settingsFake is a jobFake that keeps what a job was created with and which
// networks were made.
type settingsFake struct {
	*jobFake
	missing string // an external network that is not there
	made    []string
	specs   []orchestrator.JobSpec
}

func (f *settingsFake) CreateJob(ctx context.Context, s orchestrator.JobSpec) (string, error) {
	f.specs = append(f.specs, s)
	return f.jobFake.CreateJob(ctx, s)
}
func (f *settingsFake) PlanNetwork(_ context.Context, _ string, r config.ResolvedNetwork) (string, error) {
	if r.EngineName == f.missing {
		return "", &orchestrator.MissingNetworkError{Name: r.EngineName, Declared: r.Declared}
	}
	return "reuse external", nil
}
func (f *settingsFake) EnsureAddressedNetworks(_ context.Context, _ string, nets []config.ResolvedNetwork) error {
	for _, n := range nets {
		f.made = append(f.made, n.EngineName)
	}
	return nil
}

func settingsFixture(t *testing.T, job *config.Job) *config.DillConfig {
	t.Helper()
	job.Image, job.Command = "example/audit:1", []string{"audit"}
	cfg := &config.DillConfig{Name: "app", Engine: "docker", Services: map[string]*config.Service{},
		Networks: []config.NetworkDeclaration{{Name: "shared", Ownership: config.NetworkExternal, EngineName: "shared_default"}, {Name: "back", Ownership: config.NetworkManaged}},
		Jobs:     map[string]*config.Job{"audit": job}}
	if err := config.BindNetworks(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// fullJob sets each of the settings a job shares with a service.
func fullJob() *config.Job {
	memory, cpus, pids, yes := int64(256<<20), 1.0, 100, true
	return &config.Job{Networks: []config.NetworkAttachment{{Network: "shared"}, {Network: "back", Aliases: []string{"auditor"}}},
		ExtraHosts: []config.ExtraHost{{Hostname: "host.docker.internal", Address: config.HostGateway}},
		MemLimit:   &memory, CPUs: &cpus, PidsLimit: &pids, Init: &yes,
		Devices: []config.Device{{HostPath: "/dev/fuse"}}, Logging: &config.Logging{Driver: "json-file"}}
}

func TestJobRunsWithItsSettings(t *testing.T) {
	cfg := settingsFixture(t, fullJob())
	engine := &settingsFake{jobFake: newJobFake()}
	if err := core.RunJob(context.Background(), engine, "app", cfg, "audit", false); err != nil {
		t.Fatal(err)
	}
	spec := engine.specs[0]
	var joined []string
	for _, n := range spec.Networks {
		joined = append(joined, n.EngineName+" "+strings.Join(n.Aliases, ","))
	}
	// A job is not resolved by its name, only by what it declares.
	if want := []string{"app_back auditor", "shared_default "}; !slices.Equal(joined, want) {
		t.Errorf("networks %q, want %q", joined, want)
	}
	if !slices.Equal(engine.made, []string{"app_back", "shared_default"}) {
		t.Errorf("made %q", engine.made)
	}
	if slices.Contains(engine.calls, "network") {
		t.Error("made the stack's network, which the job does not join")
	}
	c := spec.Container
	if c == nil || *c.MemLimit != 256<<20 || *c.CPUs != 1 || *c.PidsLimit != 100 || !*c.Init || len(c.Devices) != 1 || len(c.ExtraHosts) != 1 || c.Logging.Driver != "json-file" {
		t.Errorf("container %+v", c)
	}
}

func TestJobWithoutNetworksStaysOnTheStacks(t *testing.T) {
	cfg := settingsFixture(t, &config.Job{})
	engine := &settingsFake{jobFake: newJobFake()}
	if err := core.RunJob(context.Background(), engine, "app", cfg, "audit", false); err != nil {
		t.Fatal(err)
	}
	if spec := engine.specs[0]; spec.Network != "app" || spec.Networks != nil || len(engine.made) != 0 || !slices.Contains(engine.calls, "network") {
		t.Errorf("spec %+v, made %q, calls %q", spec, engine.made, engine.calls)
	}
}

// A missing external network is refused before anything runs, also when it is a
// later job that joins it, and by the review of a run.
func TestJobMissingExternalNetworkRunsNothing(t *testing.T) {
	cfg := settingsFixture(t, &config.Job{AfterJobs: []string{"first"}, Networks: []config.NetworkAttachment{{Network: "shared"}}})
	cfg.Jobs["first"] = &config.Job{Image: "example/first:1", Command: []string{"first"}}
	engine := &settingsFake{jobFake: newJobFake(), missing: "shared_default"}
	var missing *orchestrator.MissingNetworkError
	if err := core.RunJob(context.Background(), engine, "app", cfg, "audit", false); !errors.As(err, &missing) {
		t.Fatal(err)
	}
	if _, err := core.PlanJob(context.Background(), engine, "app", cfg, "audit", false); !errors.As(err, &missing) {
		t.Fatal(err)
	}
	if len(engine.specs) != 0 || len(engine.made) != 0 {
		t.Errorf("created %d, made %q", len(engine.specs), engine.made)
	}
}

// What the engine cannot do is refused as the job's.
func TestJobEngineLimit(t *testing.T) {
	compress, size := true, int64(1<<20)
	cfg := settingsFixture(t, &config.Job{Logging: &config.Logging{Driver: "local", MaxSize: &size, Compress: &compress}})
	cfg.Engine = "podman"
	engine := &settingsFake{jobFake: newJobFake()}
	err := core.RunJob(context.Background(), engine, "app", cfg, "audit", false)
	var lacking *orchestrator.CapabilityError
	if !errors.As(err, &lacking) || !lacking.Limits[0].Job || !strings.HasPrefix(err.Error(), `job "audit": `) || len(engine.specs) != 0 {
		t.Fatal(err)
	}
}

func revisionOf(t *testing.T, job *config.Job, given config.HostDefaults) string {
	t.Helper()
	cfg := settingsFixture(t, job)
	config.ApplyHostDefaults(cfg, given, config.EngineLimits{Memory: 8 << 30, LogDriver: "json-file"})
	engine := &settingsFake{jobFake: newJobFake()}
	if err := core.RunJob(context.Background(), engine, "app", cfg, "audit", false); err != nil {
		t.Fatal(err)
	}
	return engine.specs[0].Labels[orchestrator.JobRevisionLabel]
}

// A job's revision covers each setting of the recipe and none of the host's
// defaults. A job that sets none is encoded as it was before it could.
func TestJobSettingsInRevision(t *testing.T) {
	plain := revisionOf(t, &config.Job{}, config.HostDefaults{})
	if got := revisionOf(t, &config.Job{}, config.HostDefaults{MemoryPercent: 10, PidsLimit: 5, LogMaxSize: 1 << 20}); got != plain {
		t.Error("the host's defaults changed the revision")
	}
	// Recorded before jobs had these settings.
	if want := "3c59f3db121c25a0e7e42e0bd8b1c31a0281144a81d276144dc85633437616c0"; plain != want {
		t.Errorf("revision %s, want %s", plain, want)
	}
	full := fullJob()
	for name, set := range map[string]func(*config.Job){
		"networks":   func(j *config.Job) { j.Networks = full.Networks },
		"extraHosts": func(j *config.Job) { j.ExtraHosts = full.ExtraHosts },
		"memLimit":   func(j *config.Job) { j.MemLimit = full.MemLimit },
		"cpus":       func(j *config.Job) { j.CPUs = full.CPUs },
		"pidsLimit":  func(j *config.Job) { j.PidsLimit = full.PidsLimit },
		"devices":    func(j *config.Job) { j.Devices = full.Devices },
		"init":       func(j *config.Job) { j.Init = full.Init },
		"logging":    func(j *config.Job) { j.Logging = full.Logging },
	} {
		job := &config.Job{}
		set(job)
		if revisionOf(t, job, config.HostDefaults{}) == plain {
			t.Errorf("%s does not change the revision", name)
		}
	}
	data, err := json.Marshal(&config.Job{Image: "i", Command: []string{"c"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"image":"i","command":["c"],"environment":null,"volumes":null,"user":"","pullPolicy":"","dependsOn":null,"afterJobs":null}`; string(data) != want {
		t.Errorf("job JSON %s", data)
	}
}
