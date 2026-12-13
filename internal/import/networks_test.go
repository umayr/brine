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

const networksInput = `services:
  web:
    image: nginx:alpine
    networks:
      back:
        aliases: [db, primary]
      shared:
  worker:
    image: busybox
    networks: [back, shared]
  plain:
    image: busybox
networks:
  back:
  shared:
    external: true
    name: lab-shared
  mgmt:
    driver: bridge
`

func schemaPath(t *testing.T) string {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestConvertNetworksRoundTrip(t *testing.T) {
	out, err := Convert(strings.NewReader(networksInput), schemaPath(t))
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Convert(strings.NewReader(networksInput), schemaPath(t))
	if string(out) != string(again) {
		t.Fatal("output is not deterministic")
	}
	for _, want := range []string{
		`new Network { name = "back" }`,
		`new Network { name = "shared"; ownership = "external"; engineName = "lab-shared" }`,
		`new Network { name = "mgmt"; driver = "bridge" }`,
		`new NetworkAttachment { network = "back"; aliases { "db"; "primary" } }`,
		`new NetworkAttachment { network = "shared" }`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable; skipping evaluation of generated module")
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("generated module failed to load: %v\n%s", err, out)
	}
	wantDecls := []config.NetworkDeclaration{
		{Name: "back", Ownership: "managed"},
		{Name: "mgmt", Ownership: "managed", Driver: "bridge"},
		{Name: "shared", Ownership: "external", EngineName: "lab-shared"},
	}
	if !reflect.DeepEqual(cfg.Networks, wantDecls) {
		t.Fatalf("declarations: %#v", cfg.Networks)
	}
	// List form carries no aliases; map form carries them; absent means implicit stack network.
	if got := cfg.Services["worker"].Networks; len(got) != 2 || got[0].Network != "back" || len(got[0].Aliases) != 0 {
		t.Fatalf("list form: %#v", got)
	}
	web := cfg.Services["web"].Networks
	if len(web) != 2 || web[0].Network != "back" || !reflect.DeepEqual(web[0].Aliases, []string{"db", "primary"}) || web[1].Network != "shared" {
		t.Fatalf("map form: %#v", web)
	}
	if len(cfg.Services["plain"].Networks) != 0 {
		t.Fatal("service without networks gained attachments")
	}
	res, err := cfg.Services["web"].ResolveNetworks("lab", "web")
	if err != nil || res[0].EngineName != "lab-shared" || !res[0].External || res[1].EngineName != "lab_back" {
		t.Fatalf("resolved: %#v %v", res, err)
	}
}

func TestConvertNetworksWithoutDeclarationsKeepsLegacyOutput(t *testing.T) {
	out, err := Convert(strings.NewReader("services:\n  a:\n    image: nginx\n"), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "etwork") {
		t.Fatalf("legacy output mentions networks:\n%s", out)
	}
}

func TestRejectUnsupportedNetworks(t *testing.T) {
	svc := "services:\n  a:\n    image: nginx\n"
	for name, input := range map[string]string{
		"unknown reference":      svc + "    networks: [missing]\nnetworks:\n  back:\n",
		"implicit default":       svc + "    networks: [default]\n",
		"duplicate reference":    svc + "    networks: [back, back]\nnetworks:\n  back:\n",
		"empty list":             svc + "    networks: []\nnetworks:\n  back:\n",
		"scalar":                 svc + "    networks: back\nnetworks:\n  back:\n",
		"static address":         svc + "    networks:\n      back:\n        ipv4_address: 10.0.0.5\nnetworks:\n  back:\n",
		"priority":               svc + "    networks:\n      back:\n        priority: 1\nnetworks:\n  back:\n",
		"alias interpolation":    svc + "    networks:\n      back:\n        aliases: ['${X}']\nnetworks:\n  back:\n",
		"duplicate alias":        svc + "    networks:\n      back:\n        aliases: [x, x]\nnetworks:\n  back:\n",
		"aliases not a list":     svc + "    networks:\n      back:\n        aliases: x\nnetworks:\n  back:\n",
		"with network_mode":      svc + "    network_mode: 'service:b'\n    networks: [back]\n  b:\n    image: nginx\nnetworks:\n  back:\n",
		"ipam":                   svc + "networks:\n  back:\n    ipam: {config: [{subnet: 10.0.0.0/24}]}\n",
		"driver_opts":            svc + "networks:\n  back:\n    driver_opts: {a: b}\n",
		"non-bridge driver":      svc + "networks:\n  back:\n    driver: macvlan\n",
		"overlay driver":         svc + "networks:\n  back:\n    driver: overlay\n",
		"external with driver":   svc + "networks:\n  back:\n    external: true\n    driver: bridge\n",
		"name without external":  svc + "networks:\n  back:\n    name: other\n",
		"external not boolean":   svc + "networks:\n  back:\n    external: 'true'\n",
		"external name invalid":  svc + "networks:\n  back:\n    external: true\n    name: 'a/b'\n",
		"external name builtin":  svc + "networks:\n  back:\n    external: true\n    name: host\n",
		"duplicate external":     svc + "networks:\n  a: {external: true, name: dupname}\n  b: {external: true, name: dupname}\n",
		"labels":                 svc + "networks:\n  back:\n    labels: {a: b}\n",
		"internal":               svc + "networks:\n  back:\n    internal: true\n",
		"attachable":             svc + "networks:\n  back:\n    attachable: true\n",
		"networks not a mapping": svc + "networks: [back]\n",
		"interpolated name":      svc + "networks:\n  back:\n    external: true\n    name: ${NET}\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Convert(strings.NewReader(input), "dill.pkl")
			if err == nil || out != nil {
				t.Fatalf("accepted:\n%s", input)
			}
			if strings.Contains(err.Error(), "macvlan") || strings.Contains(err.Error(), "10.0.0.5") || strings.Contains(err.Error(), "dupname") {
				t.Fatalf("error leaked input: %v", err)
			}
		})
	}
}
