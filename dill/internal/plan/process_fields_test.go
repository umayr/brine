package plan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/docker/go-units"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// matching returns a live container that agrees with svc on every compared
// field, with the config hash label set so only drift is reported.
func matching(t *testing.T, svc *config.Service) *orchestrator.LiveConfig {
	t.Helper()
	hash, err := config.ServiceConfigHash("stack", "app", svc)
	if err != nil {
		t.Fatal(err)
	}
	live := &orchestrator.LiveConfig{Image: svc.Image, HostConfigKnown: true, SystemLabels: map[string]string{"dill.config-hash": hash},
		ReadOnlyRootFS: svc.ReadOnlyRootFilesystem, GroupAdd: svc.NormalizedGroups(), WorkingDir: svc.WorkingDir, Platform: svc.Platform}
	for _, h := range svc.NormalizedExtraHosts() {
		live.ExtraHosts = append(live.ExtraHosts, h.Entry())
	}
	if l := svc.Logging; l != nil {
		live.LogDriver, live.LogOptions = l.Driver, l.Options()
	}
	vols, err := svc.NormalizedVolumes()
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vols {
		if v.Tmpfs != nil {
			live.Tmpfs = append(live.Tmpfs, orchestrator.LiveTmpfs{Target: v.Target, Options: *v.Tmpfs})
		}
	}
	return live
}

func processFixture() *config.Service {
	size, files, compress := int64(10<<20), 3, true
	return &config.Service{
		Image: "app:1", BaseDir: "/b", ReadOnlyRootFilesystem: true, GroupAdd: []config.GroupID{"65532", "video"},
		Platform: "linux/arm/v7", WorkingDir: "/app",
		ExtraHosts: []config.ExtraHost{{Hostname: "db", Address: "10.0.0.1"}, {Hostname: "gw", Address: config.HostGateway}},
		Logging:    &config.Logging{Driver: "json-file", MaxSize: &size, MaxFile: &files, Compress: &compress},
		Mounts: []json.RawMessage{
			json.RawMessage(`{"type":"tmpfs","target":"/run","size":67108864,"mode":1023,"noexec":false}`),
			json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`),
		},
	}
}

func fieldNames(diffs []FieldDiff) string {
	var out []string
	for _, d := range diffs {
		out = append(out, d.Field)
	}
	return strings.Join(out, ",")
}

func TestProcessFieldDrift(t *testing.T) {
	svc := processFixture()
	if diffs, err := diffConfigs("app", svc, matching(t, svc), "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("matching container reports drift: %+v, %v", diffs, err)
	}
	mode := 0o755
	for name, tc := range map[string]struct {
		alter func(*orchestrator.LiveConfig)
		want  string
	}{
		"readOnly":      {func(l *orchestrator.LiveConfig) { l.ReadOnlyRootFS = false }, "readOnlyRootFilesystem"},
		"groups":        {func(l *orchestrator.LiveConfig) { l.GroupAdd = []string{"65532"} }, "groupAdd"},
		"groups extra":  {func(l *orchestrator.LiveConfig) { l.GroupAdd = append(l.GroupAdd, "5") }, "groupAdd"},
		"platform":      {func(l *orchestrator.LiveConfig) { l.Platform = "linux/arm64" }, "platform"},
		"platform v6":   {func(l *orchestrator.LiveConfig) { l.Platform = "linux/arm/v6" }, "platform"},
		"workingDir":    {func(l *orchestrator.LiveConfig) { l.WorkingDir = "/" }, "workingDir"},
		"hosts":         {func(l *orchestrator.LiveConfig) { l.ExtraHosts = l.ExtraHosts[:1] }, "extraHosts"},
		"hosts order":   {func(l *orchestrator.LiveConfig) { l.ExtraHosts[0], l.ExtraHosts[1] = l.ExtraHosts[1], l.ExtraHosts[0] }, "extraHosts"},
		"driver":        {func(l *orchestrator.LiveConfig) { l.LogDriver = "local" }, "logging"},
		"max-size":      {func(l *orchestrator.LiveConfig) { l.LogOptions["max-size"] = "1000000" }, "logging"},
		"max-size bad":  {func(l *orchestrator.LiveConfig) { delete(l.LogOptions, "max-size") }, "logging"},
		"max-file":      {func(l *orchestrator.LiveConfig) { l.LogOptions["max-file"] = "4" }, "logging"},
		"compress":      {func(l *orchestrator.LiveConfig) { l.LogOptions["compress"] = "false" }, "logging"},
		"tmpfs missing": {func(l *orchestrator.LiveConfig) { l.Tmpfs = l.Tmpfs[1:] }, "tmpfs./run"},
		"tmpfs exec":    {func(l *orchestrator.LiveConfig) { l.Tmpfs[0].Options.NoExec = true }, "tmpfs./run"},
		"tmpfs suid":    {func(l *orchestrator.LiveConfig) { l.Tmpfs[1].Options.NoSuid = false }, "tmpfs./tmp"},
		"tmpfs dev":     {func(l *orchestrator.LiveConfig) { l.Tmpfs[1].Options.NoDev = false }, "tmpfs./tmp"},
		"tmpfs size":    {func(l *orchestrator.LiveConfig) { l.Tmpfs[0].Options.Size = 1 }, "tmpfs./run"},
		"tmpfs mode":    {func(l *orchestrator.LiveConfig) { l.Tmpfs[0].Options.Mode = &mode }, "tmpfs./run"},
		"tmpfs no mode": {func(l *orchestrator.LiveConfig) { l.Tmpfs[0].Options.Mode = nil }, "tmpfs./run"},
	} {
		t.Run(name, func(t *testing.T) {
			live := matching(t, svc)
			tc.alter(live)
			diffs, err := diffConfigs("app", svc, live, "", "stack")
			if err != nil {
				t.Fatal(err)
			}
			if fieldNames(diffs) != tc.want || diffs[0].Before == diffs[0].After {
				t.Fatalf("diffs = %+v, want %s", diffs, tc.want)
			}
		})
	}
}

func TestProcessFieldDriftIgnoresEngineDefaults(t *testing.T) {
	// A service that leaves platform, workingDir, logging and tmpfs size and
	// mode unset accepts whatever the engine or image filled in.
	svc := &config.Service{Image: "app:1", BaseDir: "/b", Mounts: []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`)}}
	live := matching(t, svc)
	mode := 0o1777
	live.Platform, live.WorkingDir, live.LogDriver = "linux/arm64", "/image/dir", "json-file"
	live.LogOptions = map[string]string{"max-size": "20m", "compress": "true"}
	live.Tmpfs[0].Options.Size, live.Tmpfs[0].Options.Mode = 1<<30, &mode
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("engine defaults reported as drift: %+v, %v", diffs, err)
	}
	// Exact fields are compared even when unset: a container with extras is drift.
	live.ReadOnlyRootFS, live.GroupAdd, live.ExtraHosts = true, []string{"1"}, []string{"a:10.0.0.1"}
	diffs, _ := diffConfigs("app", svc, live, "", "stack")
	if fieldNames(diffs) != "extraHosts,groupAdd,readOnlyRootFilesystem" {
		t.Fatalf("diffs = %+v", diffs)
	}
}

func TestProcessFieldDriftPodmanForms(t *testing.T) {
	svc := processFixture()
	live := matching(t, svc)
	// Podman reports no variant, rounds the log size and names json-file k8s-file.
	live.Platform, live.LogOptions, live.LogDriver = "linux/arm", nil, "k8s-file"
	live.LogSizeText = units.HumanSize(float64(10 << 20))
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || fieldNames(diffs) != "logging" {
		// max-file and compress cannot be inspected on Podman; they are rejected there instead.
		t.Fatalf("diffs = %+v, %v", diffs, err)
	}
	svc.Logging.MaxFile, svc.Logging.Compress = nil, nil
	live = matching(t, svc)
	live.Platform, live.LogOptions, live.LogDriver = "linux/arm", nil, "k8s-file"
	live.LogSizeText = units.HumanSize(float64(10 << 20))
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("podman forms reported as drift: %+v, %v", diffs, err)
	}
	live.LogSizeText = units.HumanSize(float64(20 << 20))
	if diffs, _ := diffConfigs("app", svc, live, "", "stack"); fieldNames(diffs) != "logging" {
		t.Fatalf("size drift missed: %+v", diffs)
	}
	live.LogSizeText, live.Platform = units.HumanSize(float64(10<<20)), "linux/amd64"
	if diffs, _ := diffConfigs("app", svc, live, "", "stack"); fieldNames(diffs) != "platform" {
		t.Fatalf("platform drift missed: %+v", diffs)
	}
	live.LogDriver = ""
	live.Platform = "linux/arm"
	if diffs, _ := diffConfigs("app", svc, live, "", "stack"); fieldNames(diffs) != "logging" {
		t.Fatalf("unknown driver must be reported: %+v", diffs)
	}
}

// Known Podman comparison limits: its API reports no image variant, a log size
// rounded to four digits, and no capability change for a drop of a non-default
// one. None of them may recreate an unchanged container, and a declared change
// is still seen through config_hash.
func TestPodmanComparisonLimits(t *testing.T) {
	declared := func() *config.Service {
		size := int64(10 << 20)
		return &config.Service{Image: "app:1", BaseDir: "/b", Platform: "linux/arm/v7", Logging: &config.Logging{Driver: "json-file", MaxSize: &size}}
	}
	for name, change := range map[string]func(*config.Service){
		"unchanged":               func(*config.Service) {},
		"image variant":           func(s *config.Service) { s.Platform = "linux/arm/v6" },
		"log size below rounding": func(s *config.Service) { *s.Logging.MaxSize++ },
		"non-default capability":  func(s *config.Service) { s.CapDrop = []string{"NET_RAW"} },
	} {
		t.Run(name, func(t *testing.T) {
			// The container was created from declared() and is inspected as
			// Podman reports it.
			live := matching(t, declared())
			live.Platform, live.LogOptions, live.LogDriver = "linux/arm", nil, "k8s-file"
			live.LogSizeText = units.HumanSize(float64(10 << 20))
			live.CapDropKnown, live.CapSets = true, &orchestrator.CapabilitySets{Bounding: []string{"CHOWN"}, Default: []string{"CHOWN"}}
			svc := declared()
			change(svc)
			want := "config_hash"
			if name == "unchanged" {
				want = ""
			}
			if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || fieldNames(diffs) != want {
				t.Fatalf("diffs = %+v, %v; want %q", diffs, err, want)
			}
		})
	}
}

func TestTmpfsNoLongerReportedAsVolumeDrift(t *testing.T) {
	// Podman does not list tmpfs mounts among the inspected mounts.
	svc := &config.Service{Image: "app:1", BaseDir: "/b", Mounts: []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`)}}
	live := matching(t, svc)
	if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("%+v %v", diffs, err)
	}
	live.Tmpfs = nil
	diffs, _ := diffConfigs("app", svc, live, "", "stack")
	if fieldNames(diffs) != "tmpfs./tmp" {
		t.Fatalf("%+v", diffs)
	}
	live.HostConfigKnown = false
	if diffs, _ := diffConfigs("app", svc, live, "", "stack"); len(diffs) != 0 {
		t.Fatalf("unknown host config must not invent drift: %+v", diffs)
	}
}

func TestPlatformMatchesLive(t *testing.T) {
	for _, tc := range []struct {
		want, got string
		ok        bool
	}{
		{"linux/amd64", "linux/amd64", true}, {"linux/arm64", "linux/arm64", true}, {"linux/arm64", "linux/arm", false},
		{"linux/arm/v7", "linux/arm/v7", true}, {"linux/arm/v7", "linux/arm", true}, {"linux/arm/v7", "linux/arm/v6", false},
		{"linux/amd64", "windows/amd64", false}, {"linux/amd64", "amd64", false},
	} {
		if got := platformMatchesLive(tc.want, tc.got); got != tc.ok {
			t.Errorf("%s vs %s = %v", tc.want, tc.got, got)
		}
	}
}
