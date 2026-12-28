package core_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

type storageFake struct {
	*jobFake
	specs    []orchestrator.JobSpec
	probed   []string
	probeErr error
}

func (f *storageFake) ProbeService(ctx context.Context, name string, svc *config.Service, _ string, o orchestrator.StartOptions) error {
	if len(svc.Secrets) != len(o.Files.Mounts[name]) {
		return config.ErrSecretUnavailable
	}
	f.probed = append(f.probed, name)
	return f.probeErr
}

func (f *storageFake) CreateJob(ctx context.Context, s orchestrator.JobSpec) (string, error) {
	f.specs = append(f.specs, s)
	return f.jobFake.CreateJob(ctx, s)
}

func storageConfig() *config.DillConfig {
	declared := map[string]config.VolumeDeclaration{"state": {Ownership: config.VolumeManaged}}
	job := &config.Job{
		Image: "example/migrate:1", Command: []string{"migrate"}, DeclaredVolumes: declared,
		Mounts: []json.RawMessage{
			json.RawMessage(`{"type":"volume","volume":"state","target":"/state"}`),
			json.RawMessage(`{"type":"bind","source":"/srv/data","target":"/data","readOnly":true}`),
		},
		Secrets: []config.SecretGrant{{Name: "token", Target: "/run/secrets/token", Mode: 0400}},
	}
	return &config.DillConfig{Name: "app", Engine: "docker", Volumes: declared,
		Secrets: []config.SecretRequirement{{Name: "token"}},
		Jobs:    map[string]*config.Job{"migrate": job},
		Services: map[string]*config.Service{"web": {Image: "example/web:1", DeclaredVolumes: declared,
			Hooks: &config.LifecycleHooks{BeforeUp: []config.Hook{{Job: "migrate", OnChange: "createOrReplace"}}}}},
		Files: &config.SecretFiles{Dir: "/run/dill/secrets/app",
			JobMounts: map[string][]config.ResolvedSecret{"migrate": {{Name: "token", Source: "file", Revision: "f1",
				Target: "/run/secrets/token", Mode: 0400, HostPath: "/run/dill/secrets/app/token"}}}},
	}
}

func jobRevision(t *testing.T, cfg *config.DillConfig) (string, orchestrator.JobSpec) {
	t.Helper()
	f := &storageFake{jobFake: newJobFake()}
	if err := core.RunJob(context.Background(), f, "app", cfg, "migrate", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.probed, []string{"migrate"}) {
		t.Fatal(f.probed)
	}
	return f.specs[0].Labels[orchestrator.JobRevisionLabel], f.specs[0]
}

func TestJobRunMountsVolumesBindsAndSecrets(t *testing.T) {
	_, spec := jobRevision(t, storageConfig())
	if spec.Stack != "app" || len(spec.Mounts) != 2 || len(spec.Secrets) != 1 || spec.Secrets[0].HostPath != "/run/dill/secrets/app/token" {
		t.Fatalf("%+v", spec)
	}
}

func TestJobRevisionCoversMountsAndGrantsOnly(t *testing.T) {
	base, _ := jobRevision(t, storageConfig())
	// A new secret value changes no revision: nothing of it is covered.
	changed := storageConfig()
	changed.Files.JobMounts["migrate"][0].Revision = "f2"
	if again, _ := jobRevision(t, changed); again != base {
		t.Fatal("revision follows the secret file")
	}
	// What a job without variables has recorded stays as it was.
	if base != "19fc96532a926d5b7102644b759cee35ddfa8ff833fbd50879c691362c6bdc3d" {
		t.Fatal("revision changed:", base)
	}
	for name, change := range map[string]func(*config.Job){
		"mount": func(j *config.Job) { j.Mounts = j.Mounts[:1] },
		"source": func(j *config.Job) {
			j.Mounts[1] = json.RawMessage(`{"type":"bind","source":"/srv/other","target":"/data","readOnly":true}`)
		},
		"grant":    func(j *config.Job) { j.Secrets[0].UID = 10 },
		"variable": func(j *config.Job) { j.Secrets[0].Variable = "TOKEN" },
	} {
		cfg := storageConfig()
		change(cfg.Jobs["migrate"])
		if changed, _ := jobRevision(t, cfg); changed == base {
			t.Fatal(name, "does not change the revision")
		}
	}
}

func TestJobStorageFailsBeforeAnyChange(t *testing.T) {
	rejected := errors.New("bind source does not exist")
	for name, tc := range map[string]struct {
		files *config.SecretFiles
		probe error
		want  string
	}{
		"no authorized file":  {&config.SecretFiles{Dir: "/x"}, nil, config.ErrSecretUnavailable.Error()},
		"missing bind source": {storageConfig().Files, rejected, `job "migrate": bind source does not exist`},
	} {
		for _, run := range []string{"job", "up"} {
			f := &storageFake{jobFake: newJobFake(), probeErr: tc.probe}
			cfg := storageConfig()
			cfg.Files = tc.files
			var err error
			if run == "job" {
				err = core.RunJob(context.Background(), f, "app", cfg, "migrate", false)
			} else {
				err = core.Deploy(context.Background(), cfg, core.DeployOptions{Stack: "app", Timeout: time.Second,
					Open: func(context.Context, *core.Config) (core.DeployEngine, error) { return f, nil }})
			}
			if err == nil {
				t.Fatal(name, run, "succeeded")
			}
			// Deploy refuses a missing file before it plans.
			if run == "job" && !strings.Contains(err.Error(), tc.want) {
				t.Fatal(name, run, err)
			}
			if len(f.created) != 0 || slices.ContainsFunc(f.calls, func(c string) bool { return c == "network" || strings.HasPrefix(c, "start:") }) {
				t.Fatal(name, run, "changed something", f.created, f.calls)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(name, run, err)
			}
		}
	}
}

// The value of a job's secret reaches nothing Dill produces: not the create
// request, not its labels, not an error.
func TestJobSecretValueStaysInItsFile(t *testing.T) {
	const value = "planted-job-secret"
	dir := t.TempDir()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app", "token"), []byte(value), 0o400); err != nil {
		t.Fatal(err)
	}
	root, err := secretfiles.NewRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := storageConfig()
	grant := &cfg.Jobs["migrate"].Secrets[0]
	grant.UID, grant.GID = int64(os.Getuid()), int64(os.Getgid())
	files, err := root.Resolve("app", cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Files = &files
	f := &storageFake{jobFake: newJobFake()}
	f.exits = []int{1}
	failed := core.RunJob(context.Background(), f, "app", cfg, "migrate", false)
	if failed == nil || len(f.specs) != 1 || len(f.specs[0].Secrets) != 1 {
		t.Fatal(failed, f.specs)
	}
	out, err := json.Marshal(f.specs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out)+failed.Error(), value) {
		t.Fatal("the secret value left its file")
	}
}
