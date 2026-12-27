package config

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func TestRuntimeFieldsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	svc, err := pklService(t, `
    stopSignal = "SIGRTMIN+3"
    stopGracePeriod = 2.min
    ulimits { ["nofile"] { soft = 1024; hard = 2048 }; ["memlock"] = -1 }
    sysctls { ["net.ipv4.ip_forward"] = "1"; ["kernel.shmmax"] = "1000"; ["fs.mqueue.msg_max"] = "20" }
    tty = true
    stdinOpen = true
    shmSize = 128.mib
    dns { "10.0.0.53"; "2001:DB8::1" }
    dnsSearch { "example.test" }
    dnsOptions { "ndots:2" }`)
	if err != nil {
		t.Fatal(err)
	}
	if svc.StopSignal != "SIGRTMIN+3" || *svc.StopGracePeriod != 120 || !svc.TTY || !svc.StdinOpen || *svc.ShmSize != 128<<20 {
		t.Fatalf("service = %+v", svc)
	}
	if want := map[string]Ulimit{"nofile": {1024, 2048}, "memlock": {-1, -1}}; !reflect.DeepEqual(svc.Ulimits, want) {
		t.Fatalf("ulimits = %v", svc.Ulimits)
	}
	if len(svc.Sysctls) != 3 || !reflect.DeepEqual(svc.NormalizedDNS(), []string{"10.0.0.53", "2001:db8::1"}) || svc.DNSSearch[0] != "example.test" || svc.DNSOptions[0] != "ndots:2" {
		t.Fatalf("service = %+v", svc)
	}

	for body, want := range map[string]string{
		`stopSignal = "TERM"`:                                       "stopSignal",
		`stopGracePeriod = 1500.ms`:                                 "stopGracePeriod",
		`stopGracePeriod = -1.s`:                                    "stopGracePeriod",
		`ulimits { ["as"] = 1 }`:                                    "ulimits",
		`ulimits { ["nofile"] { soft = 2; hard = 1 } }`:             "soft",
		`ulimits { ["nofile"] { soft = -1; hard = 1 } }`:            "soft",
		`sysctls { ["kernel.panic"] = "1" }`:                        "sysctls",
		`sysctls { ["vm.swappiness"] = "1" }`:                       "sysctls",
		`sysctls { ["net.core.somaxconn"] = 1 }`:                    "sysctls",
		"network = \"host\"\nsysctls { [\"net.ipv4.a\"] = \"1\" }":  "sysctls",
		"network = \"host\"\ndns { \"10.0.0.1\" }":                  "dns",
		"network { service = \"other\" }\ndnsSearch { \"a.test\" }": "dnsSearch",
		"network = \"host\"\ndnsOptions { \"ndots:1\" }":            "dnsOptions",
		`dns { "resolver.example" }`:                                "dns",
		`dnsSearch { "bad domain" }`:                                "dnsSearch",
		`dnsOptions { "a b" }`:                                      "dnsOptions",
		`shmSize = 0.b`:                                             "shmSize",
	} {
		if _, err := pklService(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

// Configurations that did not come through Pkl get the same checks.
func TestValidateRuntimeFields(t *testing.T) {
	t.Parallel()
	period, size := GracePeriod(-1), int64(0)
	for want, svc := range map[string]Service{
		"stopSignal":      {StopSignal: "SIGNOPE"},
		"stopGracePeriod": {StopGracePeriod: &period},
		"supported name":  {Ulimits: map[string]Ulimit{"as": {1, 1}}},
		"soft not above":  {Ulimits: map[string]Ulimit{"nofile": {2, 1}}},
		"not supported":   {Sysctls: map[string]string{"kernel.hostname": "x"}},
		"needs a value":   {Sysctls: map[string]string{"kernel.sem": ""}},
		"sysctl \"net.":   {Sysctls: map[string]string{"net.core.somaxconn": "1"}, NetworkOwner: "other"},
		"cannot be":       {DNS: []string{"10.0.0.1"}, NetworkMode: "host"},
		"dns must":        {DNS: []string{"::1", "0:0::1"}},
		"dnsSearch":       {DNSSearch: []string{"a b"}},
		"dnsOptions":      {DNSOptions: []string{"a", "a"}},
		"shmSize":         {ShmSize: &size},
	} {
		if err := ValidateServiceFields(&svc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	// IPC and message queue sysctls stay private to the container on any network.
	if err := ValidateServiceFields(&Service{Sysctls: map[string]string{"kernel.sem": "1 2 3 4"}, NetworkMode: "host"}); err != nil {
		t.Error(err)
	}
}

func TestRuntimeFieldsHash(t *testing.T) {
	t.Parallel()
	hash := func(svc Service) string {
		svc.Image = "nginx"
		h, err := ServiceConfigHash("app", "web", &svc)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	zero, size := GracePeriod(0), int64(1<<20)
	unset := hash(Service{})
	if unset != hash(Service{Ulimits: map[string]Ulimit{}, Sysctls: map[string]string{}, DNS: []string{}, DNSSearch: []string{}, DNSOptions: []string{}}) {
		t.Error("empty collections change the hash")
	}
	for name, svc := range map[string]Service{
		"stopSignal": {StopSignal: "SIGINT"}, "stopGracePeriod": {StopGracePeriod: &zero}, "ulimits": {Ulimits: map[string]Ulimit{"core": {0, 0}}},
		"sysctls": {Sysctls: map[string]string{"kernel.sem": "1"}}, "tty": {TTY: true}, "stdinOpen": {StdinOpen: true}, "shmSize": {ShmSize: &size},
		"dns": {DNS: []string{"10.0.0.1"}}, "dnsSearch": {DNSSearch: []string{"a.test"}}, "dnsOptions": {DNSOptions: []string{"rotate"}},
	} {
		if hash(svc) == unset {
			t.Errorf("%s does not change the hash", name)
		}
	}
	if hash(Service{DNS: []string{"2001:DB8::1"}}) != hash(Service{DNS: []string{"2001:db8::1"}}) {
		t.Error("address spelling changes the hash")
	}
}

func TestRuntimeFieldEncoding(t *testing.T) {
	t.Parallel()
	period := GracePeriod(90)
	type fields struct {
		StopGracePeriod *GracePeriod
		Ulimits         map[string]Ulimit
	}
	data, err := json.Marshal(fields{&period, map[string]Ulimit{"nofile": {1, 2}}})
	if err != nil {
		t.Fatal(err)
	}
	var got fields
	if err := json.Unmarshal(data, &got); err != nil || *got.StopGracePeriod != 90 || got.Ulimits["nofile"] != (Ulimit{1, 2}) {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	for _, bad := range []string{`null`, `"1"`, `1.5`, `{"soft":1}`, `{"soft":1,"hard":2,"extra":3}`} {
		var u Ulimit
		if err := json.Unmarshal([]byte(bad), &u); err == nil {
			t.Errorf("%s accepted as %v", bad, u)
		}
	}
}

func TestCanonicalSignal(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"SIGTERM": "SIGTERM", "term": "SIGTERM", "15": "SIGTERM", "SIGIOT": "SIGABRT", "CLD": "SIGCHLD", "poll": "SIGIO",
		"rtmin+3": "SIGRTMIN+3", "37": "SIGRTMIN+3", "SIGRTMAX-1": "SIGRTMAX-1", "64": "SIGRTMAX",
		"": "", "0": "", "33": "", "65": "", "SIGNOPE": "",
	} {
		if got, ok := CanonicalSignal(in); got != want || ok != (want != "") {
			t.Errorf("%q = %q, %v; want %q", in, got, ok, want)
		}
	}
}
