package importer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestRuntimeFieldsRender(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{"stop_signal: SIGINT", `stopSignal = "SIGINT"`},
		{"stop_signal: usr1", `stopSignal = "SIGUSR1"`},
		{"stop_grace_period: 1m30s", "stopGracePeriod = 90.s"},
		{"stop_grace_period: 0s", "stopGracePeriod = 0.s"},
		{"ulimits: {nofile: {soft: 1024, hard: 2048}, nproc: 100}", "[\"nofile\"] = new Ulimit { soft = 1024; hard = 2048 }\n        [\"nproc\"] = 100"},
		{"ulimits: {memlock: -1}", `["memlock"] = -1`},
		{"sysctls: {net.core.somaxconn: 1024}", `["net.core.somaxconn"] = "1024"`},
		{"sysctls: ['kernel.sem=250 32000 100 128']", `["kernel.sem"] = "250 32000 100 128"`},
		{"tty: true", "tty = true"},
		{"stdin_open: true", "stdinOpen = true"},
		{"shm_size: 128m", "shmSize = 128.mib"},
		{"dns: 10.0.0.1", `dns { "10.0.0.1" }`},
		{"dns: [10.0.0.1, '2001:DB8::1']", `dns { "10.0.0.1"; "2001:db8::1" }`},
		{"dns_search: a.test", `dnsSearch { "a.test" }`},
		{"dns_opt: ['ndots:2', rotate]", `dnsOptions { "ndots:2"; "rotate" }`},
	} {
		out, err := convertService(t, "    "+tc.body+"\n")
		if err != nil {
			t.Errorf("%s: %v", tc.body, err)
		} else if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in\n%s", tc.body, tc.want, out)
		}
	}
}

func TestRuntimeFieldsReject(t *testing.T) {
	for _, body := range []string{
		"stop_signal: secret_value", "stop_signal: ${S}", "stop_grace_period: 1500ms", "stop_grace_period: -1s", "stop_grace_period: secret_value",
		"ulimits: {}", "ulimits: {secret_value: 1}", "ulimits: {nofile: secret_value}", "ulimits: {nofile: {soft: 1}}", "ulimits: {nofile: {soft: 2, hard: 1}}",
		"sysctls: {kernel.panic: 1}", "sysctls: {kernel.sem: ''}", "sysctls: ['net.core.somaxconn']", "sysctls: ['secret_value=1']",
		"tty: secret_value", "stdin_open: 1", "shm_size: 0", "shm_size: secret_value",
		"dns: secret_value", "dns: []", "dns: [10.0.0.1, 10.0.0.1]", "dns_search: 'secret value'", "dns_opt: ['secret value']",
		"network_mode: host\n    dns: 10.0.0.1", "network_mode: host\n    dns_opt: [rotate]", "network_mode: host\n    sysctls: {net.core.somaxconn: 1}",
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: diagnostic leaked input or was accepted: %v", body, err)
		}
	}
}

// The generated Pkl evaluates back to the values that were imported.
func TestRuntimeFieldsEvaluate(t *testing.T) {
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Convert(strings.NewReader(`services:
  a:
    image: nginx
    stop_signal: SIGQUIT
    stop_grace_period: 2m
    ulimits: {nofile: {soft: 1, hard: 2}, core: 0}
    sysctls: {net.core.somaxconn: 1024}
    tty: true
    stdin_open: true
    shm_size: 1g
    dns: [10.0.0.1]
    dns_search: [a.test]
    dns_opt: [rotate]
`), schema)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s := cfg.Services["a"]
	if s.StopSignal != "SIGQUIT" || *s.StopGracePeriod != 120 || s.Ulimits["nofile"] != (config.Ulimit{Soft: 1, Hard: 2}) || s.Sysctls["net.core.somaxconn"] != "1024" ||
		!s.TTY || !s.StdinOpen || *s.ShmSize != 1<<30 || s.DNS[0] != "10.0.0.1" || s.DNSSearch[0] != "a.test" || s.DNSOptions[0] != "rotate" {
		t.Fatalf("service = %+v", s)
	}
}
