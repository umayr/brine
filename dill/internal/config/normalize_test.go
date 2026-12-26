package config

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func raw(s string) json.RawMessage { return json.RawMessage(s) }

// --- NormalizePorts ---

func TestNormalizePorts_objects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want PortBinding
	}{
		{`{"target":80,"published":8080}`, PortBinding{Published: "8080", Target: "80", Protocol: "tcp"}},
		{`{"target":80}`, PortBinding{Target: "80", Protocol: "tcp"}},
		{`{"target":80,"published":8080,"protocol":"tcp","hostIp":"127.0.0.1"}`, PortBinding{HostIP: "127.0.0.1", Published: "8080", Target: "80", Protocol: "tcp"}},
		{`{"target":80,"published":8080,"protocol":"udp"}`, PortBinding{Published: "8080", Target: "80", Protocol: "udp"}},
		{`{"target":53,"published":0,"protocol":"sctp","hostIp":"::1"}`, PortBinding{HostIP: "::1", Published: "0", Target: "53", Protocol: "sctp"}},
	}
	for _, tc := range tests {
		got, err := NormalizePorts([]json.RawMessage{raw(tc.in)})
		if err != nil {
			t.Errorf("NormalizePorts(%s): unexpected error: %v", tc.in, err)
			continue
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("NormalizePorts(%s) = %+v, want %+v", tc.in, got[0], tc.want)
		}
	}
}

func TestNormalizePorts_invalid(t *testing.T) {
	t.Parallel()
	tests := []string{
		`"8080:80"`,
		`{}`,
		`{"target":0}`,
		`{"target":70000}`,
		`{"target":80,"published":-1}`,
		`{"target":80,"published":65536}`,
		`{"target":80,"protocol":"http"}`,
		`{"target":80,"hostIp":"127.0.0.1"}`,
		`{"target":80,"published":80,"hostIp":"not-an-ip"}`,
		`{"target":80,"published":80,"hostIp":""}`,
		`{"target":80,"extra":1}`,
	}
	for _, tc := range tests {
		if _, err := NormalizePorts([]json.RawMessage{raw(tc)}); err == nil {
			t.Errorf("NormalizePorts(%s): expected error", tc)
		}
	}
}

// --- NormalizeVolumes ---

func TestNormalizeVolumes_volume(t *testing.T) {
	t.Parallel()
	got, err := NormalizeVolumes([]json.RawMessage{raw(`{"type":"volume","volume":"mydata","target":"/data","readOnly":true}`)}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := VolumeMount{Type: "volume", Source: "mydata", Target: "/data", ReadOnly: true}
	if len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, want %+v", got[0], want)
	}
}

func TestNormalizeVolumes_bindAbsolute(t *testing.T) {
	t.Parallel()
	got, err := NormalizeVolumes([]json.RawMessage{raw(`{"type":"bind","source":"/host/path","target":"/container"}`)}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := VolumeMount{Type: "bind", Source: "/host/path", Target: "/container"}
	if len(got) != 1 || got[0] != want {
		t.Errorf("got %+v, want %+v", got[0], want)
	}
}

func TestNormalizeVolumes_bindRelative(t *testing.T) {
	t.Parallel()
	baseDir := "/project"
	got, err := NormalizeVolumes([]json.RawMessage{
		raw(`{"type":"bind","source":"./data","target":"/container"}`),
		raw(`{"type":"bind","source":"../shared","target":"/shared"}`),
	}, baseDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got[0].Source != filepath.Join(baseDir, "data") || got[1].Source != "/shared" {
		t.Errorf("got %+v", got)
	}
}

func TestNormalizeVolumes_tmpfs(t *testing.T) {
	t.Parallel()
	got, err := NormalizeVolumes([]json.RawMessage{raw(`{"type":"tmpfs","target":"/data"}`)}, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := VolumeMount{Type: "tmpfs", Target: "/data", Tmpfs: &TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("got %+v, want %+v", got[0], want)
	}
}

func TestNormalizeVolumes_invalidMounts(t *testing.T) {
	t.Parallel()
	cases := []string{
		`"mydata:/data"`,
		`"/data"`,
		`{"target":"/data"}`,
		`{"type":"volume","target":"/data"}`,
		`{"type":"volume","volume":"","target":"/data"}`,
		`{"type":"volume","volume":"-bad","target":"/data"}`,
		`{"type":"volume","volume":"a/b","target":"/data"}`,
		`{"type":"volume","volume":"data","source":"/host","target":"/data"}`,
		`{"type":"volume","volume":"data","target":"/data","externalVolume":true}`,
		`{"type":"volume","volume":"data","target":"/data","name":"x"}`,
		`{"type":"bind","target":"/data"}`,
		`{"type":"bind","source":"/host","volume":"data","target":"/data"}`,
		`{"type":"bind","source":"host","target":"/data"}`,
		`{"type":"bind","source":"/host/","target":"/data"}`,
		`{"type":"bind","source":"/host/../x","target":"/data"}`,
		`{"type":"bind","source":"./","target":"/data"}`,
		`{"type":"bind","source":".//x","target":"/data"}`,
		`{"type":"tmpfs","source":"/host","target":"/data"}`,
		`{"type":"tmpfs","volume":"v","target":"/data"}`,
		`{"type":"tmpfs","target":"/data","readOnly":true}`,
		`{"type":"nfs","source":"host:/data","target":"/data"}`,
		`{"type":"tmpfs","target":"/"}`,
		`{"type":"tmpfs","target":"data"}`,
		`{"type":"tmpfs","target":"/data/"}`,
		`{"type":"tmpfs","target":"/a//b"}`,
		`{"type":"tmpfs","target":"/a/./b"}`,
		`{"type":"tmpfs","target":"/a/../b"}`,
	}
	for _, c := range cases {
		if _, err := NormalizeVolumes([]json.RawMessage{raw(c)}, ""); err == nil {
			t.Errorf("NormalizeVolumes(%s): expected error", c)
		}
	}
}

func TestNormalizeVolumes_distinctTargets(t *testing.T) {
	t.Parallel()
	_, err := NormalizeVolumes([]json.RawMessage{
		raw(`{"type":"tmpfs","target":"/data"}`),
		raw(`{"type":"bind","source":"/host","target":"/data"}`),
	}, "")
	if err == nil || !strings.Contains(err.Error(), `two mounts at "/data"`) {
		t.Fatalf("error = %v", err)
	}
}

func TestNormalizedVolumes_resolvesDeclarations(t *testing.T) {
	t.Parallel()
	svc := &Service{
		DeclaredVolumes: map[string]VolumeDeclaration{
			"plain":    {Ownership: VolumeManaged},
			"named":    {Ownership: VolumeManaged, Name: "custom"},
			"external": {Ownership: VolumeExternal, Name: "shared"},
		},
		Mounts: []json.RawMessage{
			raw(`{"type":"volume","volume":"plain","target":"/a"}`),
			raw(`{"type":"volume","volume":"named","target":"/b"}`),
			raw(`{"type":"volume","volume":"external","target":"/c"}`),
		},
	}
	got, err := svc.NormalizedVolumes()
	if err != nil {
		t.Fatal(err)
	}
	if got[0].EngineName("app") != "app_plain" || got[0].Declaration != nil || got[1].EngineName("app") != "custom" || got[1].Declaration == nil || !got[2].External || got[2].EngineName("app") != "shared" {
		t.Fatalf("got %+v", got)
	}
	svc.Mounts = []json.RawMessage{raw(`{"type":"volume","volume":"missing","target":"/a"}`)}
	if _, err := svc.NormalizedVolumes(); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared volume accepted: %v", err)
	}
}

func TestHasHealthCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		test string
		want bool
	}{
		{`["CMD","true"]`, true},
		{`["CMD-SHELL","true"]`, true},
		{`["NONE"]`, false},
	} {
		svc := &Service{HealthCheck: &HealthCheck{Test: raw(tc.test)}}
		if got := svc.HasHealthCheck(); got != tc.want {
			t.Errorf("HasHealthCheck(%s) = %v, want %v", tc.test, got, tc.want)
		}
	}
	if (&Service{}).HasHealthCheck() {
		t.Error("service without healthcheck has one")
	}
}

func TestNormalizeHealthCheckTest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in    string
		valid bool
	}{
		{`["NONE"]`, true},
		{`["CMD","true"]`, true},
		{`["CMD","curl","-f","http://x"]`, true},
		{`["CMD-SHELL","true"]`, true},
		{`"true"`, false},
		{`[]`, false},
		{`["NONE","x"]`, false},
		{`["CMD"]`, false},
		{`["CMD",""]`, false},
		{`["CMD-SHELL"]`, false},
		{`["CMD-SHELL","a","b"]`, false},
		{`["CMD-SHELL"," "]`, false},
		{`["true"]`, false},
	} {
		_, err := NormalizeHealthCheckTest(raw(tc.in))
		if (err == nil) != tc.valid {
			t.Errorf("NormalizeHealthCheckTest(%s) error = %v", tc.in, err)
		}
	}
}

// --- ParsePklDuration ---

func TestParsePklDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  time.Duration
	}{
		{`{"value":1,"unit":"ns"}`, time.Nanosecond},
		{`{"value":1,"unit":"us"}`, time.Microsecond},
		{`{"value":1,"unit":"ms"}`, time.Millisecond},
		{`{"value":30,"unit":"s"}`, 30 * time.Second},
		{`{"value":5,"unit":"min"}`, 5 * time.Minute},
		{`{"value":2,"unit":"h"}`, 2 * time.Hour},
		{`{"value":1,"unit":"d"}`, 24 * time.Hour},
	}
	for _, tc := range tests {
		r := json.RawMessage(tc.input)
		got, err := ParsePklDuration(&r)
		if err != nil {
			t.Errorf("ParsePklDuration(%s): unexpected error: %v", tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParsePklDuration(%s) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestParsePklDuration_nil(t *testing.T) {
	t.Parallel()
	got, err := ParsePklDuration(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %v", got)
	}
}

func TestParsePklDuration_unknownUnit(t *testing.T) {
	t.Parallel()
	r := json.RawMessage(`{"value":1,"unit":"fortnight"}`)
	_, err := ParsePklDuration(&r)
	if err == nil {
		t.Error("expected error for unknown unit")
	}
}

// --- stack-scoped volumes ---

func TestVolumeEngineName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		vm    VolumeMount
		stack string
		want  string
	}{
		{"managed prefix", VolumeMount{Type: "volume", Source: "data"}, "app", "app_data"},
		{"external", VolumeMount{Type: "volume", Source: "shared", External: true}, "app", "shared"},
		{"explicit name", VolumeMount{Type: "volume", Source: "data", Name: "custom"}, "app", "custom"},
		{"external name", VolumeMount{Type: "volume", Source: "data", Name: "custom", External: true}, "app", "custom"},
		{"bind", VolumeMount{Type: "bind", Source: "/host/data"}, "app", "/host/data"},
		{"anonymous", VolumeMount{Type: "volume"}, "app", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.vm.EngineName(tc.stack); got != tc.want {
				t.Errorf("EngineName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveVolumes(t *testing.T) {
	t.Parallel()
	in := []VolumeMount{
		{Type: "volume", Source: "data", Target: "/data"},
		{Type: "bind", Source: "/host", Target: "/hostdata"},
		{Type: "volume", Source: "shared", Target: "/shared", External: true},
	}
	got := ResolveVolumes(in, "app")
	if got[0].Source != "app_data" || got[1].Source != "/host" || got[2].Source != "shared" {
		t.Fatalf("resolved = %+v", got)
	}
	if in[0].Source != "data" {
		t.Fatalf("original was mutated: %+v", in[0])
	}
}
