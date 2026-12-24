package importer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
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
		"duplicate reference":    svc + "    networks: [back, back]\nnetworks:\n  back:\n",
		"empty list":             svc + "    networks: []\nnetworks:\n  back:\n",
		"scalar":                 svc + "    networks: back\nnetworks:\n  back:\n",
		"address with no subnet": svc + "    networks:\n      back:\n        ipv4_address: 10.0.0.5\nnetworks:\n  back:\n",
		"address outside subnet": svc + "    networks:\n      back:\n        ipv4_address: 10.0.1.5\nnetworks:\n  back:\n    ipam: {config: [{subnet: 10.0.0.0/24}]}\n",
		"service mac_address":    svc + "    mac_address: 02:42:ac:11:00:02\n",
		"priority":               svc + "    networks:\n      back:\n        priority: 1\nnetworks:\n  back:\n",
		"alias interpolation":    svc + "    networks:\n      back:\n        aliases: ['${X}']\nnetworks:\n  back:\n",
		"duplicate alias":        svc + "    networks:\n      back:\n        aliases: [x, x]\nnetworks:\n  back:\n",
		"aliases not a list":     svc + "    networks:\n      back:\n        aliases: x\nnetworks:\n  back:\n",
		"with network_mode":      svc + "    network_mode: 'service:b'\n    networks: [back]\n  b:\n    image: nginx\nnetworks:\n  back:\n",
		"ipam options":           svc + "networks:\n  back:\n    ipam: {options: {a: b}, config: [{subnet: 10.0.0.0/24}]}\n",
		"ipam aux":               svc + "networks:\n  back:\n    ipam: {config: [{subnet: 10.0.0.0/24, aux_addresses: {a: 10.0.0.9}}]}\n",
		"two subnets":            svc + "networks:\n  back:\n    ipam: {config: [{subnet: 10.0.0.0/24}, {subnet: 10.0.1.0/24}]}\n",
		"ipv6 with no subnet":    svc + "networks:\n  back:\n    enable_ipv6: true\n",
		"driver_opts":            svc + "networks:\n  back:\n    driver_opts: {a: b}\n",
		"non-bridge driver":      svc + "networks:\n  back:\n    driver: macvlan\n",
		"overlay driver":         svc + "networks:\n  back:\n    driver: overlay\n",
		"external with driver":   svc + "networks:\n  back:\n    external: true\n    driver: bridge\n",
		"internal not boolean":   svc + "networks:\n  back:\n    internal: 'true'\n",
		"external internal":      svc + "networks:\n  back:\n    external: true\n    internal: true\n",
		"managed name builtin":   svc + "networks:\n  back:\n    name: host\n",
		"managed duplicate name": svc + "networks:\n  a: {name: dupname}\n  b: {name: dupname}\n",
		"managed vs external":    svc + "networks:\n  a: {name: dupname}\n  b: {external: true, name: dupname}\n",
		"default external":       svc + "networks:\n  default:\n    external: true\n",
		"default name":           svc + "networks:\n  default:\n    name: other\n",
		"default driver":         svc + "networks:\n  default:\n    driver: bridge\n",
		"default internal":       svc + "networks:\n  default:\n    internal: true\n",
		"default scalar":         svc + "networks:\n  default: true\n",
		"host with ports":        svc + "    network_mode: host\n    ports: ['80:80']\n",
		"none with ports":        svc + "    network_mode: none\n    ports: ['80:80']\n",
		"host with networks":     svc + "    network_mode: host\n    networks: [default]\n",
		"none with networks":     svc + "    network_mode: none\n    networks: [back]\nnetworks:\n  back:\n",
		"bridge mode":            svc + "    network_mode: bridge\n",
		"container mode":         svc + "    network_mode: 'container:x'\n",
		"external not boolean":   svc + "networks:\n  back:\n    external: 'true'\n",
		"external name invalid":  svc + "networks:\n  back:\n    external: true\n    name: 'a/b'\n",
		"external name builtin":  svc + "networks:\n  back:\n    external: true\n    name: host\n",
		"duplicate external":     svc + "networks:\n  a: {external: true, name: dupname}\n  b: {external: true, name: dupname}\n",
		"labels":                 svc + "networks:\n  back:\n    labels: {a: b}\n",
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

func TestConvertNetworkModes(t *testing.T) {
	for _, mode := range []string{"host", "none"} {
		out, err := Convert(strings.NewReader("services:\n  a:\n    image: nginx\n    network_mode: "+mode+"\n"), "dill.pkl")
		if err != nil || !strings.Contains(string(out), `networkMode = "`+mode+`"`) || strings.Contains(string(out), "networkOwner") {
			t.Fatalf("%s: %v\n%s", mode, err, out)
		}
	}
	_, err := Convert(strings.NewReader("services:\n  a:\n    image: nginx\n    network_mode: host\n    ports: ['80:80']\n"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "ports cannot be published with network_mode host") {
		t.Fatalf("host with ports: %v", err)
	}
	_, err = Convert(strings.NewReader("services:\n  a:\n    image: nginx\n    network_mode: none\n    networks: [default]\n"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "networks cannot be combined with network_mode none") {
		t.Fatalf("none with networks: %v", err)
	}
}

func TestConvertDefaultFixedNameAndInternalNetworks(t *testing.T) {
	input := `services:
  web:
    image: nginx
    networks: [default, back, authelia]
  api:
    image: busybox
    networks:
      default:
        aliases: [gateway]
networks:
  default:
  back:
    internal: true
  authelia:
    name: authelia
  renamed:
    name: other
`
	out, err := Convert(strings.NewReader(input), schemaPath(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`new Network { name = "back"; internal = true }`,
		`new Network { name = "authelia"; engineName = "authelia" }`,
		`new Network { name = "renamed"; engineName = "other" }`,
		`new NetworkAttachment { network = "default" }`,
		`new NetworkAttachment { network = "default"; aliases { "gateway" } }`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), `new Network { name = "default"`) {
		t.Errorf("default network emitted as a declaration:\n%s", out)
	}
	for _, empty := range []string{"networks:\n  default: {}\n", "networks:\n  default: null\n"} {
		if _, err := Convert(strings.NewReader("services:\n  a:\n    image: nginx\n    networks: [default]\n"+empty), "dill.pkl"); err != nil {
			t.Errorf("%q: %v", empty, err)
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
	res, err := cfg.Services["web"].ResolveNetworks("lab", "web")
	if err != nil || len(res) != 3 || res[0].EngineName != "authelia" || res[1].EngineName != "lab" || !res[1].Implicit || res[2].EngineName != "lab_back" || !res[2].Internal {
		t.Fatalf("resolved: %#v %v", res, err)
	}
}

func TestConvertNetworkAddressing(t *testing.T) {
	out, err := Convert(strings.NewReader(`services:
  a:
    image: nginx
    networks:
      lan:
        ipv4_address: 10.0.0.5
        ipv6_address: "fd00:1::5"
        mac_address: "02:42:ac:11:00:02"
networks:
  lan:
    enable_ipv6: true
    ipam:
      config:
        - {subnet: 10.0.0.0/24, ip_range: 10.0.0.128/25}
        - {subnet: "fd00:1::/64", gateway: "fd00:1::fe"}
`), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`ipv4 { subnet = "10.0.0.0/24"; gateway = "10.0.0.1"; ipRange = "10.0.0.128/25" }`,
		`ipv6 { subnet = "fd00:1::/64"; gateway = "fd00:1::fe" }`,
		`ipv4Address = "10.0.0.5"; ipv6Address = "fd00:1::5"; macAddress = "02:42:ac:11:00:02"`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
}
