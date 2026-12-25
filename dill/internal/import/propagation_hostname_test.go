package importer

import (
	"strings"
	"testing"
)

func TestPropagationAndHostnameRender(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"short ro,rslave", "volumes: ['/:/host:ro,rslave']", `new BindMount { source = "/"; target = "/host"; readOnly = true; propagation = "rslave" }`},
		{"short rslave", "volumes: ['/a:/b:rslave']", `readOnly = false; propagation = "rslave" }`},
		{"short rslave,ro", "volumes: ['/a:/b:rslave,ro']", `readOnly = true; propagation = "rslave" }`},
		{"short rw,shared", "volumes: ['/a:/b:rw,shared']", `readOnly = false; propagation = "shared" }`},
		{"short rprivate", "volumes: ['/a:/b:rprivate']", `propagation = "rprivate"`},
		{"long form", "volumes:\n      - {type: bind, source: /a, target: /b, read_only: true, bind: {create_host_path: false, propagation: rshared}}", `readOnly = true; propagation = "rshared" }`},
		{"hostname", "hostname: web-1.lan", `hostname = "web-1.lan"`},
		{"hostname with none", "network_mode: none\n    hostname: web", `hostname = "web"`},
	} {
		out, err := convertService(t, "    "+tc.body+"\n")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in\n%s", tc.name, tc.want, out)
		}
	}
	plain, err := convertService(t, "    volumes: ['/a:/b:ro']\n")
	if err != nil || strings.Contains(plain, "propagation") {
		t.Errorf("unset propagation rendered: %v\n%s", err, plain)
	}
}

func TestPropagationAndHostnameReject(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"short unknown":        {`volumes: ['/a:/b:rbogus']`, "unsupported mount option"},
		"short two":            {`volumes: ['/a:/b:rslave,shared']`, "more than once"},
		"short selinux":        {`volumes: ['/a:/b:ro,z']`, "unsupported mount option"},
		"short ro and rw":      {`volumes: ['/a:/b:ro,rw']`, "more than once"},
		"long unknown":         {"volumes:\n      - {type: bind, source: /a, target: /b, bind: {create_host_path: false, propagation: bogus}}", "bind.propagation must be one of"},
		"long interpolated":    {"volumes:\n      - {type: bind, source: /a, target: /b, bind: {create_host_path: false, propagation: '${P}'}}", "interpolation"},
		"long selinux":         {"volumes:\n      - {type: bind, source: /a, target: /b, bind: {create_host_path: false, selinux: z}}", "unsupported bind options field"},
		"hostname invalid":     {`hostname: -bad`, "RFC 1123"},
		"hostname underscore":  {`hostname: a_b`, "RFC 1123"},
		"hostname too long":    {"hostname: " + strings.Repeat("a", 65), "RFC 1123"},
		"hostname interp":      {`hostname: '${H}'`, "interpolation"},
		"hostname host net":    {"network_mode: host\n    hostname: web", "network_mode host"},
		"hostname service net": {"network_mode: 'service:b'\n    hostname: web", "service network_mode"},
		"hostname list":        {"hostname: [a]", ""},
	} {
		_, err := convertService(t, "    "+tc.body+"\n")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
