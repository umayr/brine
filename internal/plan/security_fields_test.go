package plan

import (
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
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
	// Podman reports the expanded default set, which is not comparable: capDrop is skipped.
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
