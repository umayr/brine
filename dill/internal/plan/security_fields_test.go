package plan

import (
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func securityFixture() *config.Service {
	return &config.Service{Image: "app:1", BaseDir: "/b", CapDrop: []string{"NET_RAW", "ALL"}, NoNewPrivileges: true, PidMode: "host"}
}

func matchingSecurity(t *testing.T, svc *config.Service) *orchestrator.LiveConfig {
	live := matching(t, svc)
	live.CapDrop, live.CapDropKnown, live.NoNewPrivileges, live.PIDMode = svc.NormalizedCapDrop(), true, svc.NoNewPrivileges, svc.PidMode
	return live
}

func TestSecurityFieldDrift(t *testing.T) {
	svc := securityFixture()
	if diffs, err := diffConfigs("app", svc, matchingSecurity(t, svc), "", "stack"); err != nil || len(diffs) != 0 {
		t.Fatalf("matching container reports drift: %+v, %v", diffs, err)
	}
	for name, tc := range map[string]struct {
		alter func(*orchestrator.LiveConfig)
		want  string
	}{
		"capDrop missing":  {func(l *orchestrator.LiveConfig) { l.CapDrop = nil }, "capDrop"},
		"capDrop fewer":    {func(l *orchestrator.LiveConfig) { l.CapDrop = []string{"ALL"} }, "capDrop"},
		"capDrop extra":    {func(l *orchestrator.LiveConfig) { l.CapDrop = append(l.CapDrop, "KILL") }, "capDrop"},
		"noNewPrivileges":  {func(l *orchestrator.LiveConfig) { l.NoNewPrivileges = false }, "noNewPrivileges"},
		"pidMode private":  {func(l *orchestrator.LiveConfig) { l.PIDMode = "" }, "pidMode"},
		"pidMode explicit": {func(l *orchestrator.LiveConfig) { l.PIDMode = "private" }, "pidMode"},
	} {
		t.Run(name, func(t *testing.T) {
			live := matchingSecurity(t, svc)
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
	// Removing a field is drift too: the container still has it.
	bare := &config.Service{Image: "app:1", BaseDir: "/b"}
	live := matching(t, bare)
	live.CapDrop, live.CapDropKnown, live.NoNewPrivileges, live.PIDMode = []string{"ALL"}, true, true, "host"
	diffs, err := diffConfigs("app", bare, live, "", "stack")
	if err != nil || fieldNames(diffs) != "capDrop,noNewPrivileges,pidMode" {
		t.Fatalf("removal diffs = %+v, %v", diffs, err)
	}
	// Where the engine's report is not comparable, capDrop is skipped.
	podman := matchingSecurity(t, svc)
	podman.CapDrop, podman.CapDropKnown = []string{"CHOWN", "KILL"}, false
	if diffs, err := diffConfigs("app", svc, podman, "", "stack"); err != nil || len(diffs) != 0 {
		t.Errorf("unknown capDrop reports drift: %+v, %v", diffs, err)
	}
	// Engine spellings of the default PID namespace are not drift.
	for _, mode := range []string{"", "private"} {
		live := matching(t, bare)
		live.PIDMode = mode
		if diffs, err := diffConfigs("app", bare, live, "", "stack"); err != nil || len(diffs) != 0 {
			t.Errorf("PidMode %q reports drift: %+v, %v", mode, diffs, err)
		}
	}
}

func TestPodmanCapabilityDrift(t *testing.T) {
	defaults := []string{"CHOWN", "KILL", "SETUID"}
	for name, tc := range map[string]struct {
		add, drop, live []string
		want            string // "field before>after" for each difference
	}{
		"nothing declared":             {live: defaults},
		"default dropped":              {drop: []string{"CHOWN"}, live: []string{"KILL", "SETUID"}},
		"non-default dropped":          {drop: []string{"NET_RAW"}, live: defaults},
		"ALL":                          {drop: []string{"ALL"}},
		"ALL plus default and non-def": {add: []string{"NET_ADMIN", "CHOWN"}, drop: []string{"ALL"}, live: []string{"CHOWN", "NET_ADMIN"}},
		"default added":                {add: []string{"CHOWN"}, live: defaults},
		"declared drop not applied":    {drop: []string{"CHOWN"}, live: defaults, want: "capDrop >CHOWN"},
		"other default dropped":        {drop: []string{"CHOWN"}, live: []string{"CHOWN", "SETUID"}, want: "capDrop KILL>CHOWN"},
		"host drops a default":         {live: []string{"CHOWN", "SETUID"}, want: "capDrop KILL>"},
		"ALL not applied":              {drop: []string{"ALL"}, live: defaults, want: "capDrop >ALL"},
		"host adds":                    {live: append([]string{"NET_RAW"}, defaults...), want: "capAdd NET_RAW>"},
		"dropped non-default present":  {drop: []string{"NET_RAW"}, live: append([]string{"NET_RAW"}, defaults...), want: "capAdd NET_RAW>"},
		"declared add missing":         {add: []string{"CHOWN", "NET_ADMIN"}, drop: []string{"ALL"}, live: []string{"NET_ADMIN"}, want: "capAdd NET_ADMIN>CHOWN,NET_ADMIN"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := &config.Service{Image: "app:1", BaseDir: "/b", CapAdd: tc.add, CapDrop: tc.drop}
			live := matching(t, svc)
			// What the adapter reports is restated, so capAdd here is ignored.
			live.CapAdd, live.CapDropKnown = []string{"IGNORED"}, true
			live.CapSets = &orchestrator.CapabilitySets{Bounding: tc.live, Default: defaults}
			diffs, err := diffConfigs("app", svc, live, "", "stack")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range diffs {
				got = append(got, d.Field+" "+d.Before+">"+d.After)
			}
			if strings.Join(got, ";") != tc.want {
				t.Fatalf("diffs = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDeviceDrift(t *testing.T) {
	svc := &config.Service{Image: "app:1", BaseDir: "/b", Devices: []config.Device{{HostPath: "/dev/b"}, {HostPath: "/dev/a", ContainerPath: "/dev/x", Permissions: "r"}}, GPUs: &config.GPUs{IDs: []string{"0", "1"}}}
	same := func() *orchestrator.LiveConfig {
		live := matching(t, svc)
		live.Devices, live.GPUs, live.DevicesKnown = []string{"/dev/a:/dev/x:r", "/dev/b:/dev/b:rwm"}, "device=0,1", true
		return live
	}
	for name, tc := range map[string]struct {
		alter func(*orchestrator.LiveConfig)
		want  string
	}{
		"same":            {func(*orchestrator.LiveConfig) {}, ""},
		"permissions":     {func(l *orchestrator.LiveConfig) { l.Devices[0] = "/dev/a:/dev/x:rwm" }, "devices"},
		"one more":        {func(l *orchestrator.LiveConfig) { l.Devices = append(l.Devices, "/dev/c:/dev/c:rwm") }, "devices"},
		"other GPUs":      {func(l *orchestrator.LiveConfig) { l.GPUs = "all" }, "gpus"},
		"neither":         {func(l *orchestrator.LiveConfig) { l.Devices, l.GPUs = nil, "" }, "devices,gpus"},
		"Podman, unknown": {func(l *orchestrator.LiveConfig) { l.Devices, l.GPUs, l.DevicesKnown = nil, "", false }, ""},
	} {
		live := same()
		tc.alter(live)
		if diffs, err := diffConfigs("app", svc, live, "", "stack"); err != nil || fieldNames(diffs) != tc.want {
			t.Errorf("%s: %+v, %v", name, diffs, err)
		}
	}
}
