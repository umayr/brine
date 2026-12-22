package plan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// diffRuntimeFields compares the stop, ulimit, sysctl, terminal, shared memory
// and DNS fields the desired service sets; engines and images fill in the rest.
// Removing a previously configured value is detected by config_hash. sameHash
// reports that the container was created from this definition.
func diffRuntimeFields(svc *config.Service, live *orchestrator.LiveConfig, sameHash bool) []FieldDiff {
	var diffs []FieldDiff
	add := func(field, before, after string) {
		diffs = append(diffs, FieldDiff{Field: field, Before: before, After: after})
	}
	if want := svc.StopSignal; want != "" {
		got, ok := config.CanonicalSignal(live.StopSignal)
		if !ok {
			got = live.StopSignal
		}
		if got != want {
			add("stopSignal", got, want)
		}
	}
	if want := svc.StopGracePeriod; want != nil {
		if got := live.StopTimeout; got == nil || int64(*got) != int64(*want) {
			before := ""
			if got != nil {
				before = strconv.Itoa(*got) + "s"
			}
			add("stopGracePeriod", before, strconv.FormatInt(int64(*want), 10)+"s")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(svc.Ulimits)) {
		want := svc.Ulimits[name]
		got, ok := live.Ulimits[name]
		// Rootless Podman replaces an unlimited value with the user's own
		// limit, so a container created from this definition keeps that.
		same := func(want, got int64) bool { return got == want || (want == -1 && sameHash && !live.SysctlsKnown) }
		if !ok {
			add("ulimits."+name, "", want.String())
		} else if !same(want.Soft, got.Soft) || !same(want.Hard, got.Hard) {
			add("ulimits."+name, got.String(), want.String())
		}
	}
	// Podman's inspect has no sysctls, so changes there are caught by config_hash.
	if live.SysctlsKnown {
		for _, name := range slices.Sorted(maps.Keys(svc.Sysctls)) {
			if got := live.Sysctls[name]; got != svc.Sysctls[name] {
				add("sysctls."+name, got, svc.Sysctls[name])
			}
		}
	}
	for _, f := range []struct {
		name      string
		want, got bool
	}{{"tty", svc.TTY, live.TTY}, {"stdinOpen", svc.StdinOpen, live.StdinOpen}} {
		if f.want && !f.got {
			add(f.name, "false", "true")
		}
	}
	if want := svc.ShmSize; want != nil && *want != live.ShmSize {
		add("shmSize", fmt.Sprint(live.ShmSize), fmt.Sprint(*want))
	}
	gotDNS := (&config.Service{DNS: live.DNS}).NormalizedDNS()
	for _, f := range []struct {
		name      string
		want, got []string
	}{{"dns", svc.NormalizedDNS(), gotDNS}, {"dnsSearch", svc.DNSSearch, live.DNSSearch}} {
		if len(f.want) > 0 && !slices.Equal(f.want, f.got) {
			add(f.name, strings.Join(f.got, ","), strings.Join(f.want, ","))
		}
	}
	// Options are a set: engines may reorder them.
	if len(svc.DNSOptions) > 0 && !stringSetsEqual(svc.DNSOptions, live.DNSOptions) {
		add("dnsOptions", strings.Join(sortedStrings(live.DNSOptions), ","), strings.Join(sortedStrings(svc.DNSOptions), ","))
	}
	return diffs
}
