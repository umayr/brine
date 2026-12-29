package config

import (
	"reflect"
	"strings"
	"testing"
)

// A job is refused what a service is.
func TestJobSettingsRefused(t *testing.T) {
	small, negative, zero := int64(1<<20), -1.0, 0
	attached := func(network, address string) []NetworkAttachment {
		return []NetworkAttachment{{Network: network, IPv4Address: address}}
	}
	for name, tc := range map[string]struct {
		job  Job
		want string
	}{
		"network":    {Job{Networks: attached("absent", "")}, `job "audit": unknown network "absent"`},
		"address":    {Job{Networks: attached("back", "10.1.0.5")}, "is also given to"},
		"subnet":     {Job{Networks: attached("back", "10.2.0.5")}, `job "audit" network "back": ipv4Address`},
		"extraHosts": {Job{ExtraHosts: []ExtraHost{{Hostname: "a", Address: "nowhere"}}}, `job "audit": extraHosts`},
		"memLimit":   {Job{MemLimit: &small}, `job "audit": memLimit`},
		"cpus":       {Job{CPUs: &negative}, `job "audit": cpus`},
		"pidsLimit":  {Job{PidsLimit: &zero}, `job "audit": pidsLimit`},
		"device":     {Job{Devices: []Device{{HostPath: "/etc/passwd"}}}, `job "audit": device hostPath`},
		"devices":    {Job{Devices: []Device{{HostPath: "/dev/a"}, {HostPath: "/dev/b", ContainerPath: "/dev/a"}}}, `job "audit": devices`},
		"logging":    {Job{Logging: &Logging{Driver: "none", MaxSize: &small}}, `job "audit": logging`},
	} {
		job := tc.job
		job.Image, job.Command = "i", []string{"c"}
		cfg := &DillConfig{
			Networks: []NetworkDeclaration{{Name: "back", Ownership: NetworkManaged, IPv4: &Subnet{Subnet: "10.1.0.0/24", Gateway: "10.1.0.1"}}},
			Services: map[string]*Service{"web": {Image: "i", Networks: attached("back", "10.1.0.5")}},
			Jobs:     map[string]*Job{"audit": &job},
		}
		err := BindNetworks(cfg)
		if err == nil {
			err = ValidateRuntime(cfg)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

// A host default is given only where the job sets nothing, and the recipe stays
// as it is.
func TestJobHostDefaults(t *testing.T) {
	memory, pids := int64(64<<20), -1
	cfg := &DillConfig{Jobs: map[string]*Job{
		"set":   {MemLimit: &memory, PidsLimit: &pids, Logging: &Logging{Driver: "local"}},
		"unset": {},
	}}
	given := ApplyHostDefaults(cfg, HostDefaults{MemoryPercent: 50, PidsLimit: 10, LogMaxSize: 1 << 20}, EngineLimits{Memory: 1 << 30, LogDriver: "json-file"})
	size := int64(1 << 20)
	for name, want := range map[string]struct {
		memory  int64
		pids    int
		logging Logging
		given   int
	}{
		"set":   {64 << 20, -1, Logging{Driver: "local", MaxSize: &size}, 1},
		"unset": {512 << 20, 10, Logging{Driver: "json-file", MaxSize: &size}, 3},
	} {
		c := cfg.Jobs[name].Container()
		if *c.MemLimit != want.memory || *c.PidsLimit != want.pids || !reflect.DeepEqual(*c.Logging, want.logging) || len(given.Jobs[name]) != want.given {
			t.Errorf("%s: %d %d %+v %v", name, *c.MemLimit, *c.PidsLimit, c.Logging, given.Jobs[name])
		}
	}
	if set, unset := cfg.Jobs["set"], cfg.Jobs["unset"]; unset.MemLimit != nil || unset.PidsLimit != nil || unset.Logging != nil || set.Logging.MaxSize != nil {
		t.Error("a default is in the recipe's settings")
	}
}
