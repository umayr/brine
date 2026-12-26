package importer

import (
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

func node(s string) *yaml.Node {
	var n yaml.Node
	_ = yaml.Unmarshal([]byte(s), &n)
	return n.Content[0]
}

func TestParseVolumes(t *testing.T) {
	got, err := parseVolumes(node("data: {external: true, name: engine-data}"))
	if err != nil {
		t.Fatal(err)
	}
	want := config.VolumeDeclaration{Ownership: config.VolumeExternal, Name: "engine-data"}
	if got["data"].Ownership != want.Ownership || got["data"].Name != want.Name {
		t.Fatalf("unexpected declaration: %#v", got)
	}
	for _, input := range []string{
		"data: {external: 'true', name: engine-data}",
		"data: {external: true, name: 'bad/name'}",
		"data: {external: true, name: same}\nother: {external: true, name: same}",
		"data: {external: true, name: engine-data, driver: x}",
		"data: {external: true, driver_opts: {a: b}}",
		"data: {external: true, labels: {a: b}}",
		"data: {labels: {dill.stack: x}}",
		"data: {labels: ['dill.x=1']}",
		"data: {labels: ['novalue']}",
		"data: {labels: {a: 1}}",
		"data: {driver_opts: {a: 1}}",
		"data: {driver: $D}",
		"data: {driver: ''}",
		"data: {external: 'yes'}",
		"data: {unknown: x}",
		"data: [a]",
		"data: scalar",
		"data: {name: x}\nother: {name: x}",
		"data: {external: true, name: $ENGINE}",
	} {
		out, err := parseVolumes(node(input))
		if err == nil || out != nil {
			t.Fatalf("input accepted or partial output: %s", input)
		}
		if strings.Contains(err.Error(), "engine-data") || strings.Contains(err.Error(), "bad/name") {
			t.Fatalf("error leaked input: %v", err)
		}
	}
}

func TestParseVolumeMount(t *testing.T) {
	d := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeExternal, Name: "engine-data"}}
	for _, tc := range []struct {
		text, target string
		ro           bool
	}{{"data:/var/lib/data:ro", "/var/lib/data", true}, {"data:/var/lib/data:rw", "/var/lib/data", false}} {
		m, yes, err := parseVolumeMount(node(tc.text), d)
		if err != nil || !yes || m.source != "data" || m.target != tc.target || m.readOnly != tc.ro {
			t.Fatalf("%s: %#v %v %v", tc.text, m, yes, err)
		}
	}
	m, yes, err := parseVolumeMount(node("{type: volume, source: data, target: /data, read_only: true}"), d)
	if err != nil || !yes || !m.readOnly || m.target != "/data" {
		t.Fatalf("long form: %#v %v %v", m, yes, err)
	}
	for _, text := range []string{"unknown:/data", "data:relative", "data:/a/../b", "data:/data:nocopy", "data:/data:ro,rw", "data:/data:ro:extra", `"data:/data:"`, "{type: volume, source: data, target: /data, volume: {nocopy: true}}", "{type: volume, source: data, target: /data, read_only: 'true'}", "data:/data:$MODE"} {
		out, handled, err := parseVolumeMount(node(text), d)
		if err == nil || handled || out != (mount{}) {
			t.Fatalf("accepted invalid mount %q", text)
		}
	}
	_, handled, err := parseVolumeMount(node("./host:/data"), d)
	if err != nil || handled {
		t.Fatalf("bind delegated: handled=%v err=%v", handled, err)
	}
	_, handled, err = parseVolumeMount(node("/host:/data"), d)
	if err != nil || handled {
		t.Fatalf("absolute bind delegated: handled=%v err=%v", handled, err)
	}
}

func TestParseVolumesManaged(t *testing.T) {
	got, err := parseVolumes(node("a: null\nb:\nc: {}\nd: {external: true}\ne: {external: false, name: custom}\nf:\n  driver: local\n  driver_opts: {type: nfs, o: 'addr=1'}\n  labels: ['k=v', 'e=']\ng: {labels: {x: y}}\nh: {external: true, name: ext}"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b", "c"} {
		if d := got[k]; d.Ownership != config.VolumeManaged || d.Name != "" {
			t.Fatalf("%s: %#v", k, d)
		}
	}
	if d := got["d"]; d.Ownership != config.VolumeExternal || d.Name != "d" {
		t.Fatalf("d: %#v", d)
	}
	if d := got["e"]; d.Ownership != config.VolumeManaged || d.Name != "custom" {
		t.Fatalf("e: %#v", d)
	}
	f := got["f"]
	if f.Driver != "local" || f.DriverOptions["type"] != "nfs" || f.DriverOptions["o"] != "addr=1" || f.Labels["k"] != "v" || f.Labels["e"] != "" {
		t.Fatalf("f: %#v", f)
	}
	if got["g"].Labels["x"] != "y" || got["h"].Name != "ext" {
		t.Fatalf("g/h: %#v %#v", got["g"], got["h"])
	}
	if out, err := parseVolumes(node("{}")); err != nil || len(out) != 0 {
		t.Fatalf("empty mapping: %v %v", out, err)
	}
}

func TestParseVolumeMountManaged(t *testing.T) {
	d := map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged}}
	m, yes, err := parseVolumeMount(node("data:/var/lib/data"), d)
	if err != nil || !yes || m.source != "data" || m.readOnly {
		t.Fatalf("%#v %v %v", m, yes, err)
	}
	m, yes, err = parseVolumeMount(node("{type: volume, source: data, target: /d}"), d)
	if err != nil || !yes || m.target != "/d" {
		t.Fatalf("%#v %v %v", m, yes, err)
	}
	if _, _, err = parseVolumeMount(node("other:/d"), d); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared accepted: %v", err)
	}
}

const homelabCompose = `name: apollo-monitoring
version: "3.8"
volumes:
  grafana-data: null
  blocky-cache: {}
  auth:
    external: true
    name: infisical-agent-apollo-auth
services:
  grafana:
    container_name: grafana
    image: grafana/grafana:11
    volumes:
      - grafana-data:/var/lib/grafana
      - auth:/auth:ro
`

func TestConvertNameContainerNameVolumes(t *testing.T) {
	out, err := Convert(t, strings.NewReader(homelabCompose), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`name = "apollo-monitoring"`, `containerName = "grafana"`, `["grafana-data"] {}`, `["blocky-cache"] {}`, `ownership = "external"`, `engineName = "infisical-agent-apollo-auth"`} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Index(string(out), "name = \"apollo") > strings.Index(string(out), "services {") {
		t.Fatalf("name must precede services:\n%s", out)
	}
}

func TestConvertNameContainerNameRejected(t *testing.T) {
	svc := "services: {a: {image: nginx%s}}\n"
	for name, in := range map[string]string{
		"name interpolation":     "name: $P\n" + fmtSvc(svc, ""),
		"name braces":            "name: ${P}\n" + fmtSvc(svc, ""),
		"name empty":             "name: ''\n" + fmtSvc(svc, ""),
		"name null":              "name:\n" + fmtSvc(svc, ""),
		"name invalid":           "name: bad/name\n" + fmtSvc(svc, ""),
		"name not string":        "name: 12\n" + fmtSvc(svc, ""),
		"name mapping":           "name: {a: b}\n" + fmtSvc(svc, ""),
		"container interp":       fmtSvc(svc, ", container_name: $C"),
		"container empty":        fmtSvc(svc, ", container_name: ''"),
		"container invalid":      fmtSvc(svc, ", container_name: 'a b'"),
		"container not string":   fmtSvc(svc, ", container_name: [a]"),
		"container duplicate":    "services: {a: {image: nginx, container_name: x}, b: {image: nginx, container_name: x}}\n",
		"undeclared volume":      "services: {a: {image: nginx, volumes: ['nope:/data']}}\n",
		"undeclared volume long": "services: {a: {image: nginx, volumes: [{type: volume, source: nope, target: /data}]}}\n",
		"external with driver":   fmtSvc(svc, "") + "volumes: {v: {external: true, driver: local}}\n",
		"dill label":             fmtSvc(svc, "") + "volumes: {v: {labels: {dill.x: y}}}\n",
	} {
		out, err := Convert(t, strings.NewReader(in), "dill.pkl")
		if err == nil || out != nil {
			t.Fatalf("%s: accepted:\n%s", name, out)
		}
	}
	_, err := Convert(t, strings.NewReader("name: $P\nservices: {a: {image: nginx}}\n"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("name error lacks line: %v", err)
	}
	_, err = Convert(t, strings.NewReader("services:\n  a:\n    image: nginx\n    container_name: $C\n"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("container_name error lacks line: %v", err)
	}
	_, err = Convert(t, strings.NewReader("services: {a: {image: nginx}}\nvolumes:\n  v: {external: true, labels: {a: b}}\n"), "dill.pkl")
	if err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("volume error lacks line: %v", err)
	}
}

func fmtSvc(format, extra string) string { return strings.Replace(format, "%s", extra, 1) }
