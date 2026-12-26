package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSecurityFieldsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	svc, err := pklService(t, `
    capDrop { "ALL"; "NET_RAW" }
    capAdd { "NET_BIND_SERVICE" }
    noNewPrivileges = true
    pidMode = "host"`)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(svc.CapDrop, []string{"ALL", "NET_RAW"}) || !svc.NoNewPrivileges || svc.PidMode != "host" {
		t.Fatalf("decoded: %+v", svc)
	}
	if !svc.RequiresPrivilege() || svc.PrivilegeReason() != `pidMode = "host"` {
		t.Fatalf("pidMode host reason = %q", svc.PrivilegeReason())
	}
	plain, err := pklService(t, `capDrop { "NET_RAW" }
    noNewPrivileges = false`)
	if err != nil || plain.RequiresPrivilege() || plain.NoNewPrivileges {
		t.Fatalf("capDrop alone must not need privilege: %+v %v", plain, err)
	}
}

func TestSecurityFieldsRejectedByPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	for name, body := range map[string]string{
		"capDrop unknown":         `capDrop { "NOPE" }`,
		"capDrop CAP_ prefix":     `capDrop { "CAP_NET_RAW" }`,
		"capDrop lower case":      `capDrop { "all" }`,
		"capDrop duplicate":       `capDrop { "NET_RAW"; "NET_RAW" }`,
		"capDrop ALL duplicate":   `capDrop { "ALL"; "ALL" }`,
		"capDrop in capAdd":       `capAdd { "NET_ADMIN" }` + "\n    " + `capDrop { "NET_ADMIN" }`,
		"capDrop ALL in capAdd":   `capAdd { "ALL" }`,
		"capDrop number":          `capDrop { 1 }`,
		"capDrop string":          `capDrop = "ALL"`,
		"noNewPrivileges string":  `noNewPrivileges = "true"`,
		"noNewPrivileges int":     `noNewPrivileges = 1`,
		"pidMode private":         `pidMode = "private"`,
		"pidMode container":       `pidMode = "container:x"`,
		"pidMode Host":            `pidMode = "Host"`,
		"pidMode boolean":         `pidMode = true`,
		"securityOpt passthrough": `securityOpt { "seccomp=unconfined" }`,
	} {
		if svc, err := pklService(t, body); err == nil {
			t.Errorf("%s accepted: %+v", name, svc)
		}
	}
}

func TestJobSecurityFieldsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(job string) (*DillConfig, error) {
		source := fmt.Sprintf("amends \"file://%s\"\nconfig {\n  jobs { [\"j\"] { image = \"alpine\"; command = List(\"true\")\n%s\n } }\n  services { [\"web\"] { image = \"nginx\" } }\n}\n", schema, job)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	cfg, err := load(`capDrop { "ALL" }; noNewPrivileges = true`)
	if err != nil {
		t.Fatal(err)
	}
	if j := cfg.Jobs["j"]; !slices.Equal(j.CapDrop, []string{"ALL"}) || !j.NoNewPrivileges {
		t.Fatalf("decoded: %+v", j)
	}
	for _, bad := range []string{`capDrop { "NOPE" }`, `capDrop { "ALL"; "ALL" }`, `noNewPrivileges = "yes"`, `pidMode = "host"`} {
		if _, err := load(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestValidateSecurityFields(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		svc  Service
		want string
	}{
		"unknown":       {Service{CapDrop: []string{"NOPE"}}, "capDrop"},
		"prefixed":      {Service{CapDrop: []string{"CAP_CHOWN"}}, "capDrop"},
		"duplicate":     {Service{CapDrop: []string{"CHOWN", "CHOWN"}}, "duplicated"},
		"add and drop":  {Service{CapAdd: []string{"NET_ADMIN"}, CapDrop: []string{"NET_ADMIN"}}, "both capAdd and capDrop"},
		"pidMode other": {Service{PidMode: "private"}, "pidMode"},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &tc.svc}})
			if err == nil || !strings.Contains(err.Error(), `service "web"`) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	ok := Service{CapDrop: []string{"ALL"}, CapAdd: []string{"NET_BIND_SERVICE"}, NoNewPrivileges: true, PidMode: "host"}
	if err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &ok}}); err != nil {
		t.Fatalf("drop ALL with a specific add must be valid: %v", err)
	}
}

func TestSecurityFieldsHash(t *testing.T) {
	t.Parallel()
	base := func() *Service { return &Service{Image: "app:1", BaseDir: "/b"} }
	want := hashOf(t, base())
	explicit := base()
	explicit.CapDrop, explicit.NoNewPrivileges, explicit.PidMode = []string{}, false, ""
	if hashOf(t, explicit) != want {
		t.Fatal("unset security fields changed the hash")
	}
	payload, err := serviceHashPayload("stk", "web", explicit)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"CapDrop", "NoNewPrivileges", "PidMode"} {
		if strings.Contains(string(payload), key) {
			t.Errorf("unset %s appears in the hash payload", key)
		}
	}
	for name, mutate := range map[string]func(*Service){
		"capDrop":         func(s *Service) { s.CapDrop = []string{"ALL"} },
		"noNewPrivileges": func(s *Service) { s.NoNewPrivileges = true },
		"pidMode":         func(s *Service) { s.PidMode = "host" },
	} {
		s := base()
		mutate(s)
		if hashOf(t, s) == want {
			t.Errorf("%s did not change the hash", name)
		}
	}
	a, b := base(), base()
	a.CapDrop, b.CapDrop = []string{"NET_RAW", "CHOWN"}, []string{"CHOWN", "NET_RAW"}
	if hashOf(t, a) != hashOf(t, b) {
		t.Fatal("capDrop order changed the hash")
	}
}

func TestJobSecurityFields(t *testing.T) {
	t.Parallel()
	cfg := &DillConfig{Jobs: map[string]*Job{"j": {Image: "alpine", Command: []string{"true"}, CapDrop: []string{"ALL"}, NoNewPrivileges: true}}}
	if err := validateLifecycle(cfg); err != nil {
		t.Fatal(err)
	}
	for name, drop := range map[string][]string{"unknown": {"NOPE"}, "duplicate": {"KILL", "KILL"}} {
		cfg.Jobs["j"].CapDrop = drop
		if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), `job "j"`) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Unset fields stay out of the serialized job, so down-hook digests are unchanged.
	plain := &Job{Image: "alpine", Command: []string{"true"}}
	if b, _ := jsonMarshal(plain); strings.Contains(string(b), "capDrop") || strings.Contains(string(b), "noNewPrivileges") {
		t.Fatalf("unset job fields serialized: %s", b)
	}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }
