package plan

import (
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestRuntimeFieldDrift(t *testing.T) {
	period, size := config.GracePeriod(45), int64(1<<20)
	svc := &config.Service{
		Image: "app:1", BaseDir: "/b", StopSignal: "SIGABRT", StopGracePeriod: &period,
		Ulimits: map[string]config.Ulimit{"nofile": {Soft: 1, Hard: 2}, "memlock": {Soft: -1, Hard: -1}},
		Sysctls: map[string]string{"kernel.sem": "1"}, TTY: true, StdinOpen: true, ShmSize: &size,
		DNS: []string{"2001:DB8::1"}, DNSSearch: []string{"a.test"}, DNSOptions: []string{"rotate", "ndots:2"},
	}
	fixture := func() *orchestrator.LiveConfig {
		live := matching(t, svc)
		timeout := 45
		// An engine may spell the signal, address and option order differently.
		live.StopSignal, live.StopTimeout = "SIGIOT", &timeout
		live.Ulimits = map[string]config.Ulimit{"nofile": {Soft: 1, Hard: 2}, "memlock": {Soft: -1, Hard: -1}, "nproc": {Soft: 9, Hard: 9}}
		live.Sysctls, live.SysctlsKnown = map[string]string{"kernel.sem": "1", "net.ipv4.ping_group_range": "0 0"}, true
		live.TTY, live.StdinOpen, live.ShmSize = true, true, size
		live.DNS, live.DNSSearch, live.DNSOptions = []string{"2001:db8::1"}, []string{"a.test"}, []string{"ndots:2", "rotate"}
		return live
	}
	drift := func(live *orchestrator.LiveConfig) string {
		t.Helper()
		diffs, err := diffConfigs("app", svc, live, "", "stack")
		if err != nil {
			t.Fatal(err)
		}
		return fieldNames(diffs)
	}
	if got := drift(fixture()); got != "" {
		t.Fatalf("matching container reports drift: %s", got)
	}
	for want, alter := range map[string]func(*orchestrator.LiveConfig){
		"stopSignal":         func(l *orchestrator.LiveConfig) { l.StopSignal = "SIGTERM" },
		"stopGracePeriod":    func(l *orchestrator.LiveConfig) { l.StopTimeout = nil },
		"ulimits.nofile":     func(l *orchestrator.LiveConfig) { l.Ulimits["nofile"] = config.Ulimit{Soft: 1, Hard: 3} },
		"ulimits.memlock":    func(l *orchestrator.LiveConfig) { delete(l.Ulimits, "memlock") },
		"sysctls.kernel.sem": func(l *orchestrator.LiveConfig) { l.Sysctls["kernel.sem"] = "2" },
		"tty":                func(l *orchestrator.LiveConfig) { l.TTY = false },
		"stdinOpen":          func(l *orchestrator.LiveConfig) { l.StdinOpen = false },
		"shmSize":            func(l *orchestrator.LiveConfig) { l.ShmSize = 1 },
		"dns":                func(l *orchestrator.LiveConfig) { l.DNS = nil },
		"dnsSearch":          func(l *orchestrator.LiveConfig) { l.DNSSearch = []string{"b.test"} },
		"dnsOptions":         func(l *orchestrator.LiveConfig) { l.DNSOptions = []string{"rotate"} },
	} {
		live := fixture()
		alter(live)
		if got := drift(live); got != want {
			t.Errorf("diffs = %q, want %q", got, want)
		}
	}
	// Podman reports no sysctls, and rootless Podman replaces unlimited ulimits
	// with the user's own limit: neither is drift for an unchanged definition.
	live := fixture()
	live.Sysctls, live.SysctlsKnown = nil, false
	live.Ulimits["memlock"] = config.Ulimit{Soft: 8192, Hard: 8192}
	hash, err := config.ServiceConfigHash("stack", "app", svc)
	if err != nil {
		t.Fatal(err)
	}
	live.SystemLabels["dill.config-hash"] = hash
	if got := drift(live); got != "" {
		t.Errorf("podman diffs = %q", got)
	}
}
