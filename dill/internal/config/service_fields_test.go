package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCpusetDecodeCanonical(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`[0]`:                  "0",
		`[0,2,"4-7"]`:          "0,2,4-7",
		`[5,3,"0-1"]`:          "0-1,3,5",
		`[0,1]`:                "0-1",
		`["0-3","2-5"]`:        "0-5",
		`[2,2,2]`:              "2",
		`["0-0"]`:              "0",
		`[10,"2-3",4,"20-22"]`: "2-4,10,20-22",
	} {
		var c Cpuset
		if err := json.Unmarshal([]byte(in), &c); err != nil || string(c) != want {
			t.Errorf("%s: got %q, %v; want %q", in, c, err, want)
		}
	}
	for _, in := range []string{`[]`, `"0-1"`, `0`, `[-1]`, `[1.5]`, `["a"]`, `["3-1"]`, `["1-"]`, `["-1"]`, `["1-2-3"]`, `["5"]`, `[""]`, `[null]`, `[1e2]`, `[true]`} {
		var c Cpuset
		if err := json.Unmarshal([]byte(in), &c); err == nil {
			t.Errorf("%s accepted as %q", in, c)
		}
	}
}

func TestCpusetMarshalRoundTrip(t *testing.T) {
	t.Parallel()
	var c Cpuset
	if err := json.Unmarshal([]byte(`[0,2,"4-7"]`), &c); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) != `[0,2,"4-7"]` {
		t.Fatalf("got %s, %v", b, err)
	}
}

func TestCanonicalCpuset(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"0-1": "0-1", "1,0": "0-1", "0,2-5": "0,2-5", "3,1,2": "1-3", "0-1,1-4": "0-4"} {
		if got, err := CanonicalCpuset(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ",", "a", "1-", "-1", "3-1", "1,,2"} {
		if _, err := CanonicalCpuset(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestDeviceNormalizedAndValidation(t *testing.T) {
	t.Parallel()
	d := Device{HostPath: "/dev/dri/card0"}.Normalized()
	if d.ContainerPath != "/dev/dri/card0" || d.Permissions != "rwm" {
		t.Fatalf("defaults: %+v", d)
	}
	for _, ok := range []Device{{HostPath: "/dev/null"}, {HostPath: "/dev/fuse", ContainerPath: "/x/y", Permissions: "rw"}, {HostPath: "/dev/a", ContainerPath: "/"}} {
		if err := ValidateDevice(ok); err != nil {
			t.Errorf("%+v rejected: %v", ok, err)
		}
	}
	for _, bad := range []Device{
		{HostPath: ""}, {HostPath: "dev/null"}, {HostPath: "/etc/passwd"}, {HostPath: "/dev/"}, {HostPath: "/dev"},
		{HostPath: "/dev/../etc"}, {HostPath: "/dev/./null"}, {HostPath: "/dev//null"}, {HostPath: "/dev/null/"},
		{HostPath: "/dev/null", ContainerPath: "rel"}, {HostPath: "/dev/null", ContainerPath: "/a/../b"}, {HostPath: "/dev/null", ContainerPath: "/a/"},
		{HostPath: "/dev/null", Permissions: "x"}, {HostPath: "/dev/null", Permissions: "wr"}, {HostPath: "/dev/null", Permissions: "rr"},
	} {
		if err := ValidateDevice(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestValidateServiceFields(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		svc  Service
		want string
	}{
		"unknown capability":   {Service{CapAdd: []string{"NOPE"}}, "capAdd"},
		"prefixed capability":  {Service{CapAdd: []string{"CAP_CHOWN"}}, "capAdd"},
		"lowercase capability": {Service{CapAdd: []string{"chown"}}, "capAdd"},
		"duplicate capability": {Service{CapAdd: []string{"CHOWN", "CHOWN"}}, "duplicated"},
		"bad device":           {Service{Devices: []Device{{HostPath: "/etc/x"}}}, "hostPath"},
		"duplicate device":     {Service{Devices: []Device{{HostPath: "/dev/a"}, {HostPath: "/dev/b", ContainerPath: "/dev/a"}}}, "duplicated"},
		"bad cpuset":           {Service{Cpuset: "3-1"}, "cpuset"},
		"noncanonical cpuset":  {Service{Cpuset: "1,0"}, "canonical"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &DillConfig{Services: map[string]*Service{"web": &tc.svc}}
			err := ValidateRuntime(cfg)
			if err == nil || !strings.Contains(err.Error(), `service "web"`) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	ok := Service{CapAdd: []string{"CHOWN", "SYS_ADMIN"}, Devices: []Device{{HostPath: "/dev/a"}, {HostPath: "/dev/b", ContainerPath: "/dev/c", Permissions: "r"}}, Cpuset: "0,2-5"}
	if err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &ok}}); err != nil {
		t.Fatal(err)
	}
}

func TestRequiresPrivilege(t *testing.T) {
	t.Parallel()
	for _, c := range Capabilities {
		svc := &Service{CapAdd: []string{c}}
		if got, want := svc.RequiresPrivilege(), IsDangerousCapability(c); got != want {
			t.Errorf("%s: %v want %v", c, got, want)
		}
	}
	dangerous := []string{"SYS_ADMIN", "SYS_MODULE", "SYS_RAWIO", "SYS_PTRACE", "BPF", "PERFMON", "MAC_ADMIN", "DAC_READ_SEARCH"}
	for _, c := range dangerous {
		svc := &Service{CapAdd: []string{"CHOWN", c}}
		if !svc.RequiresPrivilege() || !strings.Contains(svc.PrivilegeReason(), c) {
			t.Errorf("%s not gated: %q", c, svc.PrivilegeReason())
		}
	}
	if !(&Service{Privileged: true}).RequiresPrivilege() || (&Service{}).RequiresPrivilege() || (*Service)(nil).RequiresPrivilege() {
		t.Fatal("privileged flag handling")
	}
	if _, ok := DangerousCapability([]string{"CAP_SYS_ADMIN"}); !ok {
		t.Fatal("engine spelling not recognised")
	}
}

// pklService evaluates one service body against the real schema.
func pklService(t *testing.T, body string) (*Service, error) {
	t.Helper()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	source := fmt.Sprintf("amends \"file://%s\"\nconfig {\n  services { [\"web\"] {\n    image = \"nginx\"\n%s\n  } }\n}\n", schema, body)
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(context.Background(), path)
	if err != nil {
		return nil, err
	}
	return cfg.Services["web"], nil
}

func TestStrictResourceTypesActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	svc, err := pklService(t, `
    capAdd { "NET_ADMIN"; "SYS_ADMIN" }
    devices { new { hostPath = "/dev/dri/card0" } new { hostPath = "/dev/fuse"; containerPath = "/dev/f"; permissions = "rw" } }
    cpuset { 0; 2; new CpuRange { first = 4; last = 7 } }
    memLimit = 1.5.gib
    memReservation = 512.mib
    cpus = 1.5
    cpuShares = 512
    pidsLimit = -1`)
	if err != nil {
		t.Fatal(err)
	}
	if string(svc.Cpuset) != "0,2,4-7" || *svc.MemLimit != 3<<29 || *svc.MemReservation != 512<<20 || *svc.CPUs != 1.5 || *svc.PidsLimit != -1 || *svc.CPUShares != 512 {
		t.Fatalf("decoded: %+v", svc)
	}
	if len(svc.Devices) != 2 || svc.Devices[0] != (Device{HostPath: "/dev/dri/card0", Permissions: "rwm"}) || svc.Devices[1].ContainerPath != "/dev/f" {
		t.Fatalf("devices: %+v", svc.Devices)
	}
	if !svc.RequiresPrivilege() {
		t.Fatal("SYS_ADMIN not gated")
	}
	for name, body := range map[string]string{
		"capability typo":       `capAdd { "SYS_ADMN" }`,
		"capability prefix":     `capAdd { "CAP_CHOWN" }`,
		"duplicate capability":  `capAdd { "CHOWN"; "CHOWN" }`,
		"device outside dev":    `devices { new { hostPath = "/etc/shadow" } }`,
		"device traversal":      `devices { new { hostPath = "/dev/../etc/shadow" } }`,
		"device dot segment":    `devices { new { hostPath = "/dev/./null" } }`,
		"device trailing slash": `devices { new { hostPath = "/dev/null/" } }`,
		"device bad perms":      `devices { new { hostPath = "/dev/null"; permissions = "x" } }`,
		"device relative dest":  `devices { new { hostPath = "/dev/null"; containerPath = "null" } }`,
		"device duplicate":      `devices { new { hostPath = "/dev/a" } new { hostPath = "/dev/b"; containerPath = "/dev/a" } }`,
		"device old string":     `devices { "/dev/null:/dev/null" }`,
		"cpuset empty":          `cpuset {}`,
		"cpuset string":         `cpuset = "0-1"`,
		"cpuset negative":       `cpuset { -1 }`,
		"cpuset reversed":       `cpuset { new CpuRange { first = 3; last = 1 } }`,
		"memLimit string":       `memLimit = "512m"`,
		"memLimit too small":    `memLimit = 5.mib`,
		"memReservation zero":   `memReservation = 0.b`,
		"reservation over limit": `memLimit = 64.mib
    memReservation = 65.mib`,
		"cpus string":         `cpus = "0.5"`,
		"cpus too small":      `cpus = 0.009`,
		"cpuShares 1":         `cpuShares = 1`,
		"cpuShares too large": `cpuShares = 262145`,
		"pidsLimit zero":      `pidsLimit = 0`,
		"pidsLimit -2":        `pidsLimit = -2`,
	} {
		t.Run("reject/"+name, func(t *testing.T) {
			if _, err := pklService(t, body); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	for name, body := range map[string]string{
		"boundaries": `memLimit = 6.mib
    memReservation = 6.mib
    cpus = 0.01
    cpuShares = 2
    pidsLimit = 1`,
		"cpus integer":   `cpus = 2`,
		"max shares":     `cpuShares = 262144`,
		"decimal memory": `memLimit = 1.5.gb`,
	} {
		t.Run("accept/"+name, func(t *testing.T) {
			if _, err := pklService(t, body); err != nil {
				t.Fatal(err)
			}
		})
	}
}
