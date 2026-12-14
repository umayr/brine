package config

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func bindService(mount string) *Service {
	return &Service{Image: "app:1", BaseDir: "/b", Mounts: []json.RawMessage{json.RawMessage(mount)}}
}

func TestBindPropagationNormalization(t *testing.T) {
	for _, p := range BindPropagations {
		vms, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(`{"type":"bind","source":"/a","target":"/b","propagation":"` + p + `"}`)}, "/b")
		if err != nil || vms[0].Propagation != p || vms[0].EffectivePropagation() != p {
			t.Errorf("%s: %+v %v", p, vms, err)
		}
	}
	vms, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(`{"type":"bind","source":"/a","target":"/b"}`)}, "/b")
	if err != nil || vms[0].Propagation != "" || vms[0].EffectivePropagation() != "rprivate" {
		t.Fatalf("unset: %+v %v", vms, err)
	}
	for name, raw := range map[string]string{
		"unknown":      `{"type":"bind","source":"/a","target":"/b","propagation":"bogus"}`,
		"upper case":   `{"type":"bind","source":"/a","target":"/b","propagation":"RSLAVE"}`,
		"volume mount": `{"type":"volume","volume":"v","target":"/b","propagation":"rslave"}`,
		"tmpfs mount":  `{"type":"tmpfs","target":"/b","propagation":"rslave"}`,
	} {
		if _, err := NormalizeVolumes([]json.RawMessage{json.RawMessage(raw)}, "/b"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got := (VolumeMount{Type: "volume", Propagation: ""}).EffectivePropagation(); got != "" {
		t.Errorf("volume propagation = %q", got)
	}
}

// The golden hash was computed before propagation and hostname existed, so it
// proves existing services keep their hash.
func TestPropagationAndHostnameHashStability(t *testing.T) {
	const golden = "44293b1f969a77c5d4596e3c95ce200d5af23e16ef6f9a97dbca4a198fdf4437"
	base := `{"type":"bind","source":"/srv/data","target":"/data","readOnly":true}`
	if got := hashOf(t, bindService(base)); got != golden {
		t.Fatalf("hash of an unchanged service moved: %s", got)
	}
	// The engine default spelled out is the same service.
	explicit := bindService(`{"type":"bind","source":"/srv/data","target":"/data","readOnly":true,"propagation":"rprivate"}`)
	if got := hashOf(t, explicit); got != golden {
		t.Fatalf("explicit rprivate changed the hash: %s", got)
	}
	payload, err := serviceHashPayload("stk", "web", explicit)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Propagation", "Hostname"} {
		if strings.Contains(string(payload), key) {
			t.Errorf("unset %s appears in the hash payload", key)
		}
	}
	for name, svc := range map[string]*Service{
		"rslave":   bindService(`{"type":"bind","source":"/srv/data","target":"/data","readOnly":true,"propagation":"rslave"}`),
		"private":  bindService(`{"type":"bind","source":"/srv/data","target":"/data","readOnly":true,"propagation":"private"}`),
		"hostname": func() *Service { s := bindService(base); s.Hostname = "web"; return s }(),
	} {
		if hashOf(t, svc) == golden {
			t.Errorf("%s did not change the hash", name)
		}
	}
	a, b := bindService(base), bindService(base)
	a.Hostname, b.Hostname = "Web.Lan", "web.lan"
	if hashOf(t, a) != hashOf(t, b) {
		t.Error("hostname case changed the hash")
	}
}

func TestValidateHostname(t *testing.T) {
	label := strings.Repeat("a", 63)
	for _, tc := range []struct {
		name string
		svc  Service
		ok   bool
	}{
		{"unset", Service{}, true},
		{"simple", Service{Hostname: "web"}, true},
		{"dotted", Service{Hostname: "web-1.lan"}, true},
		{"64 chars", Service{Hostname: label[:62] + ".c"}, true},
		{"65 chars", Service{Hostname: label + ".cc"}, false},
		{"label 64", Service{Hostname: strings.Repeat("a", 64)}, false},
		{"leading hyphen", Service{Hostname: "-a"}, false},
		{"underscore", Service{Hostname: "a_b"}, false},
		{"trailing dot", Service{Hostname: "a."}, false},
		{"bridge", Service{Hostname: "web", NetworkMode: "bridge"}, true},
		{"none", Service{Hostname: "web", NetworkMode: "none"}, true},
		{"host network", Service{Hostname: "web", NetworkMode: "host"}, false},
		{"network owner", Service{Hostname: "web", NetworkOwner: "b"}, false},
		{"host network no hostname", Service{NetworkMode: "host"}, true},
	} {
		err := ValidateServiceFields(&tc.svc)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}
	}
	if !(&Service{Hostname: "h"}).HasProcessFields() {
		t.Error("hostname is not a process field")
	}
	if (&Service{Hostname: "h"}).RequiresPrivilege() {
		t.Error("hostname must not need privilege")
	}
}

func TestPropagationAndHostnameActualPkl(t *testing.T) {
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	svc, err := pklService(t, `
    hostname = "Web-1.lan"
    mounts {
      new BindMount { source = "/"; target = "/host"; readOnly = true; propagation = "rslave" }
      new BindMount { source = "/srv"; target = "/srv" }
    }`)
	if err != nil {
		t.Fatal(err)
	}
	vms, err := svc.NormalizedVolumes()
	if err != nil || svc.Hostname != "Web-1.lan" || vms[0].Propagation != "rslave" || vms[1].Propagation != "" {
		t.Fatalf("decoded %+v %+v %v", svc, vms, err)
	}
	if svc.RequiresPrivilege() {
		t.Fatal("rslave must not need --allow-privileged")
	}
	for name, body := range map[string]string{
		"propagation unknown":    `mounts { new BindMount { source = "/a"; target = "/b"; propagation = "bogus" } }`,
		"propagation upper":      `mounts { new BindMount { source = "/a"; target = "/b"; propagation = "RSLAVE" } }`,
		"propagation unbind":     `mounts { new BindMount { source = "/a"; target = "/b"; propagation = "rbind" } }`,
		"propagation bool":       `mounts { new BindMount { source = "/a"; target = "/b"; propagation = true } }`,
		"propagation on volume":  `mounts { new VolumeMount { volume = "v"; target = "/b"; propagation = "rslave" } }`,
		"propagation on tmpfs":   `mounts { new TmpfsMount { target = "/b"; propagation = "rslave" } }`,
		"hostname empty":         `hostname = ""`,
		"hostname underscore":    `hostname = "a_b"`,
		"hostname leading dash":  `hostname = "-a"`,
		"hostname label 64":      `hostname = "` + strings.Repeat("a", 64) + `"`,
		"hostname 65 chars":      `hostname = "` + strings.Repeat("a", 63) + `.cc"`,
		"hostname int":           `hostname = 1`,
		"hostname with host net": `hostname = "web"` + "\n    " + `networkMode = "host"`,
		"hostname with owner":    `hostname = "web"` + "\n    " + `networkOwner = "other"`,
	} {
		if svc, err := pklService(t, body); err == nil {
			t.Errorf("%s accepted: %+v", name, svc)
		}
	}
	if _, err := pklService(t, `hostname = "web"`+"\n    "+`networkMode = "none"`); err != nil {
		t.Errorf("hostname with networkMode none rejected: %v", err)
	}
}
