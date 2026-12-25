package plan

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// Evidence for #16: real configuration changes surface as named plan diff
// entries (and a recreate), not only as a changed config hash. Existing
// coverage that is not repeated here:
//   - resource drift per field with a matching hash: TestDiffConfigsResourceDrift
//   - resource removal: TestDiffConfigsResourceRemoval
//   - changed image reference: TestDiffConfigs_imageNameChangedWins and the
//     "changed-desired-reference" case of TestPinnedImageRepresentationRequiresContentAndDesiredProvenance
//   - moved tag / rebuilt local image: TestDiffConfigs_imageIDChanged
//   - stack-scoped and external volumes match their live mounts:
//     TestDiffConfigs_stackScopedVolumeMatches, TestDiffConfigs_externalVolumeMatches

type evidenceSource struct {
	enginetest.Empty
	live    *orchestrator.LiveConfig
	imageID string
	volume  string
}

func (s *evidenceSource) InspectConfig(context.Context, string) (*orchestrator.LiveConfig, error) {
	c := *s.live
	return &c, nil
}
func (s *evidenceSource) LocalImageID(context.Context, string, string) (string, error) {
	return s.imageID, nil
}
func (s *evidenceSource) ListStack(context.Context, string) ([]string, error) {
	return []string{"stack_app"}, nil
}
func (s *evidenceSource) PlanVolume(context.Context, string, string, config.VolumeDeclaration) (string, error) {
	return s.volume, nil
}

func evidenceService(baseDir string, declared map[string]config.VolumeDeclaration, mounts ...string) *config.Service {
	svc := &config.Service{Image: "app:1", BaseDir: baseDir, DeclaredVolumes: declared}
	for _, m := range mounts {
		svc.Mounts = append(svc.Mounts, json.RawMessage(m))
	}
	return svc
}

// liveFrom builds the container the engine would hold after applying svc.
func liveFrom(t *testing.T, svc *config.Service) *orchestrator.LiveConfig {
	t.Helper()
	hash, err := config.ServiceConfigHash("stack", "app", svc)
	if err != nil {
		t.Fatal(err)
	}
	vols, err := svc.NormalizedVolumes()
	if err != nil {
		t.Fatal(err)
	}
	vols = config.ResolveVolumes(vols, "stack")
	return &orchestrator.LiveConfig{
		Image: svc.Image, ImageID: "sha256:aaaaaaaaaaaaaaaa", Volumes: vols,
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": "app", "dill.config-hash": hash},
	}
}

func evidenceChange(t *testing.T, desired *config.Service, src *evidenceSource) (*Plan, Change) {
	t.Helper()
	cfg := &config.DillConfig{Name: "stack", Engine: "docker", Services: map[string]*config.Service{"app": desired}}
	p, err := Compute(context.Background(), cfg, src, "stack")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range p.Changes {
		if c.Service == "app" {
			return p, c
		}
	}
	t.Fatalf("no change for app: %+v", p.Changes)
	return nil, Change{}
}

func fieldDiff(c Change, field string) *FieldDiff {
	for i := range c.Diffs {
		if c.Diffs[i].Field == field {
			return &c.Diffs[i]
		}
	}
	return nil
}

func TestPlanEvidenceChangedBindSource(t *testing.T) {
	old := evidenceService("/checkout", nil, `{"type":"bind","source":"/srv/old","target":"/data"}`)
	src := &evidenceSource{live: liveFrom(t, old), imageID: "sha256:aaaaaaaaaaaaaaaa"}
	_, c := evidenceChange(t, old, src)
	if c.Kind != KindNoop {
		t.Fatalf("unchanged service must be noop: %+v", c)
	}
	desired := evidenceService("/checkout", nil, `{"type":"bind","source":"/srv/new","target":"/data"}`)
	_, c = evidenceChange(t, desired, src)
	d := fieldDiff(c, "volume./data")
	if c.Kind != KindRecreate || d == nil || d.Before != "bind:/srv/old:/data" || d.After != "bind:/srv/new:/data" {
		t.Fatalf("changed bind source: %+v", c)
	}
	if fieldDiff(c, "config_hash") == nil {
		t.Fatalf("hash entry missing: %+v", c.Diffs)
	}
}

// The hash covers the resolved host path, so a checkout move changes it only
// when the effective host storage changes.
func TestPlanEvidenceCheckoutMove(t *testing.T) {
	t.Run("absolute source ignores the checkout", func(t *testing.T) {
		old := evidenceService("/checkout-one", nil, `{"type":"bind","source":"/srv/data","target":"/data"}`)
		src := &evidenceSource{live: liveFrom(t, old), imageID: "sha256:aaaaaaaaaaaaaaaa"}
		_, c := evidenceChange(t, evidenceService("/elsewhere/checkout-two", nil, `{"type":"bind","source":"/srv/data","target":"/data"}`), src)
		if c.Kind != KindNoop || len(c.Diffs) != 0 {
			t.Fatalf("moved checkout recreated an unchanged absolute bind: %+v", c)
		}
	})
	t.Run("relative source reaching the same host path", func(t *testing.T) {
		old := evidenceService("/srv/one/stack", nil, `{"type":"bind","source":"../data","target":"/data"}`)
		src := &evidenceSource{live: liveFrom(t, old), imageID: "sha256:aaaaaaaaaaaaaaaa"}
		_, c := evidenceChange(t, evidenceService("/srv/one/moved", nil, `{"type":"bind","source":"../data","target":"/data"}`), src)
		if c.Kind != KindNoop || len(c.Diffs) != 0 {
			t.Fatalf("same effective host path recreated: %+v", c)
		}
	})
	t.Run("relative source inside the checkout follows it", func(t *testing.T) {
		old := evidenceService("/checkout-one", nil, `{"type":"bind","source":"./data","target":"/data"}`)
		src := &evidenceSource{live: liveFrom(t, old), imageID: "sha256:aaaaaaaaaaaaaaaa"}
		_, c := evidenceChange(t, evidenceService("/checkout-two", nil, `{"type":"bind","source":"./data","target":"/data"}`), src)
		d := fieldDiff(c, "volume./data")
		if c.Kind != KindRecreate || d == nil || d.Before != "bind:/checkout-one/data:/data" || d.After != "bind:/checkout-two/data:/data" {
			t.Fatalf("the effective host path changed and must be reported: %+v", c)
		}
	})
}

func TestPlanEvidenceChangedVolumeDeclaration(t *testing.T) {
	mount := `{"type":"volume","volume":"data","target":"/data"}`
	managed := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged}}
	old := evidenceService("/checkout", managed, mount)
	src := &evidenceSource{live: liveFrom(t, old), imageID: "sha256:aaaaaaaaaaaaaaaa", volume: "reuse managed"}

	t.Run("managed to external changes the engine volume", func(t *testing.T) {
		external := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeExternal, Name: "shared"}}
		_, c := evidenceChange(t, evidenceService("/checkout", external, mount), src)
		d := fieldDiff(c, "volume./data")
		if c.Kind != KindRecreate || d == nil || d.Before != "volume:stack_data:/data" || d.After != "volume:shared:/data" {
			t.Fatalf("declaration ownership change: %+v", c)
		}
	})
	t.Run("fixed name changes the engine volume", func(t *testing.T) {
		named := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged, Name: "fixed-data"}}
		_, c := evidenceChange(t, evidenceService("/checkout", named, mount), src)
		d := fieldDiff(c, "volume./data")
		if c.Kind != KindRecreate || d == nil || d.After != "volume:fixed-data:/data" {
			t.Fatalf("declaration name change: %+v", c)
		}
	})
	t.Run("driver options do not touch the container", func(t *testing.T) {
		// Driver, options and labels belong to the volume, not to the container
		// hash. The planner reports them as a volume action instead.
		tuned := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged, Driver: "local", DriverOptions: map[string]string{"type": "tmpfs"}}}
		desired := evidenceService("/checkout", tuned, mount)
		a, err := config.ServiceConfigHash("stack", "app", old)
		if err != nil {
			t.Fatal(err)
		}
		b, err := config.ServiceConfigHash("stack", "app", desired)
		if err != nil || a != b {
			t.Fatalf("volume driver options changed the container hash: %s %s %v", a, b, err)
		}
		src.volume = "recreate required"
		p, c := evidenceChange(t, desired, src)
		if c.Kind != KindNoop || len(p.Volumes) != 1 || p.Volumes[0] != (VolumeAction{Name: "stack_data", Action: "recreate required"}) {
			t.Fatalf("volume declaration change not surfaced as a volume action: %+v %+v", p.Volumes, c)
		}
	})
}

// pullPolicy is not hashed: it decides when to pull, not what to run. Under
// "always" the plan sees a new resolved image only through the local image ID.
func TestPlanEvidenceResolvedImageUnderPullAlways(t *testing.T) {
	svc := &config.Service{Image: "app:latest", PullPolicy: "always"}
	never := &config.Service{Image: "app:latest", PullPolicy: "never"}
	a, err := config.ServiceConfigHash("stack", "app", svc)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := config.ServiceConfigHash("stack", "app", never); a != b {
		t.Fatal("pull policy changed the config hash")
	}
	src := &evidenceSource{live: liveFrom(t, svc), imageID: "sha256:aaaaaaaaaaaaaaaa"}
	_, c := evidenceChange(t, svc, src)
	if c.Kind != KindNoop {
		t.Fatalf("same resolved image must be noop: %+v", c)
	}
	src.imageID = "sha256:bbbbbbbbbbbbbbbb"
	_, c = evidenceChange(t, svc, src)
	d := fieldDiff(c, "image_id")
	if c.Kind != KindRecreate || d == nil || d.Before != "aaaaaaaaaaaa" || d.After != "bbbbbbbbbbbb" || len(c.Diffs) != 1 {
		t.Fatalf("new resolved digest: %+v", c)
	}
	// A changed reference is its own entry, not an image_id one.
	changed := &config.Service{Image: "app:2", PullPolicy: "always"}
	_, c = evidenceChange(t, changed, src)
	if d := fieldDiff(c, "image"); c.Kind != KindRecreate || d == nil || d.Before != "app:latest" || d.After != "app:2" || fieldDiff(c, "image_id") != nil {
		t.Fatalf("changed reference: %+v", c)
	}
}

// A changed limit and a changed reservation each get a field entry next to the
// hash entry when the container was created from the previous configuration.
func TestPlanEvidenceResourceLimitAndReservationChange(t *testing.T) {
	old := &config.Service{Image: "app:1", MemLimit: ptr(int64(512 << 20)), MemReservation: ptr(int64(128 << 20))}
	live := liveFrom(t, old)
	live.Resources, _ = config.NormalizeResources(old)
	src := &evidenceSource{live: live, imageID: "sha256:aaaaaaaaaaaaaaaa"}
	desired := &config.Service{Image: "app:1", MemLimit: ptr(int64(1024 << 20)), MemReservation: ptr(int64(256 << 20)), CPUs: ptr(1.5)}
	_, c := evidenceChange(t, desired, src)
	if c.Kind != KindRecreate || fieldDiff(c, "config_hash") == nil {
		t.Fatalf("resource change: %+v", c)
	}
	for field, want := range map[string][2]string{
		"memLimit":       {"536870912", "1073741824"},
		"memReservation": {"134217728", "268435456"},
		"cpus":           {"0", "1.5"},
	} {
		d := fieldDiff(c, field)
		if d == nil || d.Before != want[0] || d.After != want[1] {
			t.Errorf("%s: %+v", field, d)
		}
	}
}
