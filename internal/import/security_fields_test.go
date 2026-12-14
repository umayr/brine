package importer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
)

func TestSecurityFieldsRender(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"cap_drop list", "cap_drop: [NET_RAW, cap_mknod]", `capDrop { "NET_RAW"; "MKNOD" }`},
		{"cap_drop ALL", "cap_drop: [ALL]\n    cap_add: [NET_BIND_SERVICE]", `capDrop { "ALL" }`},
		{"no-new-privileges bare", "security_opt: [no-new-privileges]", "noNewPrivileges = true"},
		{"no-new-privileges true", "security_opt: ['no-new-privileges:true']", "noNewPrivileges = true"},
		{"pid host", "pid: host", `pidMode = "host"`},
		{"bind trailing slash", "volumes: ['/var/lib/docker/:/var/lib/docker:ro']", `source = "/var/lib/docker"`},
		{"bind target trailing slash", "volumes: ['/srv/a:/data/']", `target = "/data"`},
		{"bind root", "volumes: ['/:/host:ro']", `source = "/"`},
		{"bind long form trailing slash", "volumes:\n      - {type: bind, source: /srv/a/, target: /data/, bind: {create_host_path: false}}", `source = "/srv/a"`},
		{"entrypoint without command", "entrypoint: [/bin/run, --flag]", `entrypoint = List("/bin/run", "--flag")`},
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
}

func TestSecurityFieldsReject(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"cap_drop empty":         {`cap_drop: []`, "non-empty list"},
		"cap_drop scalar":        {`cap_drop: ALL`, "non-empty list"},
		"cap_drop unknown":       {`cap_drop: [NOPE]`, "unsupported capability"},
		"cap_drop duplicate":     {`cap_drop: [NET_RAW, CAP_NET_RAW]`, "duplicate"},
		"cap_drop interp":        {`cap_drop: ['${C}']`, "interpolation"},
		"cap_add and cap_drop":   {"cap_add: [NET_ADMIN]\n    cap_drop: [NET_ADMIN]", "both cap_add and cap_drop"},
		"security_opt seccomp":   {`security_opt: [seccomp=unconfined]`, "only security_opt"},
		"security_opt apparmor":  {`security_opt: ['apparmor:unconfined']`, "only security_opt"},
		"security_opt false":     {`security_opt: ['no-new-privileges:false']`, "only security_opt"},
		"security_opt mixed":     {`security_opt: [no-new-privileges, label=disable]`, "only security_opt"},
		"security_opt duplicate": {`security_opt: [no-new-privileges, 'no-new-privileges:true']`, "duplicate"},
		"security_opt empty":     {`security_opt: []`, "non-empty list"},
		"security_opt interp":    {`security_opt: ['${S}']`, "interpolation"},
		"pid service":            {`pid: 'service:b'`, "only pid: host"},
		"pid container":          {`pid: 'container:b'`, "only pid: host"},
		"pid empty":              {`pid: ''`, "only pid: host"},
	} {
		_, err := convertService(t, "    "+tc.body+"\n")
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}

func TestDependsOnRestartMessage(t *testing.T) {
	_, err := Convert(strings.NewReader("services: {a: {image: nginx, depends_on: {b: {condition: service_started, restart: true}}}, b: {image: redis}}"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "depends_on restart: true is unsupported") {
		t.Fatalf("got %v", err)
	}
}

func TestSecurityFieldsEvaluateInSchema(t *testing.T) {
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
    cap_drop: [ALL]
    cap_add: [NET_BIND_SERVICE]
    security_opt: ['no-new-privileges:true']
    pid: host
    entrypoint: [/bin/run]
    volumes: ['/var/lib/docker/:/var/lib/docker:ro']
`), schema)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("generated module failed to load: %v\n%s", err, out)
	}
	s := cfg.Services["a"]
	if !reflect.DeepEqual(s.CapDrop, []string{"ALL"}) || !s.NoNewPrivileges || s.PidMode != "host" || !s.RequiresPrivilege() || len(s.Command) != 0 {
		t.Fatalf("decoded %+v\n%s", s, out)
	}
}
