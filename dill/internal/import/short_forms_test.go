package importer

import (
	"strings"
	"testing"
)

func convertService(t *testing.T, body string) (string, error) {
	t.Helper()
	out, err := Convert(t, strings.NewReader("services:\n  a:\n    image: nginx\n"+body), "dill.pkl")
	return string(out), err
}

func TestListFormEnvironment(t *testing.T) {
	mapped, err := convertService(t, "    environment:\n      A: \"x-${V}\"\n      E: \"\"\n      C: b=c\n")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := convertService(t, "    environment:\n      - A=x-${V}\n      - E=\n      - C=b=c\n")
	if err != nil {
		t.Fatal(err)
	}
	if mapped != listed {
		t.Fatalf("list form differs from mapping form:\n%s\n---\n%s", listed, mapped)
	}
	if !strings.Contains(listed, `["C"] = "b=c"`) || !strings.Contains(listed, `["E"] = ""`) {
		t.Fatalf("unexpected output:\n%s", listed)
	}
	for name, body := range map[string]string{
		"bare bad name": "    environment:\n      - A:-x\n",
		"non-string":    "    environment:\n      - 1\n",
		"mapping item":  "    environment:\n      - {A: b}\n",
		"duplicate":     "    environment:\n      - A=1\n      - A=2\n",
		"bad name":      "    environment:\n      - 1A=x\n",
		"empty name":    "    environment:\n      - =x\n",
		"dollar key":    "    environment:\n      - $A=x\n",
		"bad interp":    "    environment:\n      - A=${1bad}\n",
		"scalar":        "    environment: A=1\n",
		"unquoted bool": "    environment:\n      - true\n",
	} {
		_, err := convertService(t, body)
		if err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: expected line-numbered error, got %v", name, err)
		}
	}
}

func TestListFormLabels(t *testing.T) {
	mapped, err := convertService(t, "    labels:\n      a: \"x-${V}\"\n      e: \"\"\n      c: b=c\n")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := convertService(t, "    labels:\n      - a=x-${V}\n      - e=\n      - c=b=c\n")
	if err != nil {
		t.Fatal(err)
	}
	if mapped != listed {
		t.Fatalf("list form differs from mapping form:\n%s\n---\n%s", listed, mapped)
	}
	for name, body := range map[string]string{
		"bare key":   "    labels:\n      - traefik.enable\n",
		"non-string": "    labels:\n      - 1\n",
		"duplicate":  "    labels:\n      - a=1\n      - a=2\n",
		"reserved":   "    labels:\n      - dill.stack=x\n",
		"empty key":  "    labels:\n      - =x\n",
		"dollar key": "    labels:\n      - $a=x\n",
		"bad interp": "    labels:\n      - a=${1bad}\n",
	} {
		_, err := convertService(t, body)
		if err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: expected line-numbered error, got %v", name, err)
		}
	}
}

func TestShortFormBindMounts(t *testing.T) {
	long, err := convertService(t, "    volumes:\n      - {type: bind, source: /a, target: /b, read_only: true, bind: {create_host_path: false}}\n      - {type: bind, source: /c, target: /d, bind: {create_host_path: false}}\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"    volumes:\n      - /a:/b:ro\n      - /c:/d\n",
		"    volumes:\n      - /a:/b:ro\n      - /c:/d:rw\n",
	} {
		short, err := convertService(t, body)
		if err != nil {
			t.Fatal(err)
		}
		if short != long {
			t.Fatalf("short form differs from long form:\n%s\n---\n%s", short, long)
		}
	}
	mixed, err := convertService(t, "    volumes:\n      - data:/var/data\n      - /a:/b\nvolumes:\n  data:\n")
	if err != nil || !strings.Contains(mixed, "/var/data") || !strings.Contains(mixed, `"/a"`) {
		t.Fatalf("named and bind short forms do not combine: %v\n%s", err, mixed)
	}
	for name, v := range map[string]string{
		"unknown volume mode": "data:/b:nocopy",
		"unknown propagation": "/a:/b:rbogus",
		"ro twice":            "/a:/b:ro,rw",
		"two propagations":    "/a:/b:rslave,rshared",
		"propagation twice":   "/a:/b:rslave,rslave",
		"trailing comma":      "/a:/b:ro,",
		"nocopy":              "/a:/b:nocopy",
		"empty mode":          "/a:/b:",
		"too many parts":      "/a:/b:ro:x",
		"parent":              "../a:/b",
		"whole folder":        ".:/b",
		"hidden parent":       "./a/../../b:/c",
		"non-canonical":       "/a/../b:/c",
		"relative target":     "/a:b",
		"target clean":        "/a:/b/../c",
		"missing target":      "/a",
		"undeclared named":    "nope:/b",
	} {
		_, err := convertService(t, "    volumes:\n      - \""+v+"\"\n")
		if err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: expected line-numbered error, got %v", name, err)
		}
	}
}

func TestShortFormDiagnosticsDoNotIncludeInput(t *testing.T) {
	for _, body := range []string{
		"    environment:\n      - $secret_value=x\n",
		"    labels:\n      - secret_value\n",
		"    volumes:\n      - /secret_value:/b:secret_value\n",
		"    volumes:\n      - ~secret_value/x:/b\n",
	} {
		_, err := convertService(t, body)
		if err == nil || strings.Contains(err.Error(), "secret_value") {
			t.Errorf("diagnostic leaked input or was accepted: %v", err)
		}
	}
}

func TestConvertRendersTypedObjects(t *testing.T) {
	compose := `name: demo
volumes: {pg: {}}
services:
  db:
    image: postgres:16
    volumes: [pg:/var/lib/postgresql/data, /srv/conf:/conf:ro]
    ports: ["127.0.0.1:5432:5432", "5353:53/udp"]
    healthcheck: {test: [CMD, pg_isready, -U, app], interval: 10s}
  app:
    image: nginx
    depends_on: {db: {condition: service_healthy}}
    healthcheck: {test: pg_isready}
  worker:
    image: nginx
    depends_on: [db]
`
	out, err := Convert(t, strings.NewReader(compose), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`["postgres"] { target = 5432; published = 5432; hostIp = "127.0.0.1" }`,
		`["dns"] { target = 53; published = 5353; protocol = "udp" }`,
		`["/var/lib/postgresql/data"] { volume = "pg" }`,
		`["/conf"] = new BindMount { source = "/srv/conf"; readOnly = true }`,
		`["db"] { condition = "healthy" }`,
		`["db"] { condition = "started" }`,
		`test { "pg_isready"; "-U"; "app" }`,
		`test = "pg_isready"`,
		"    mounts {\n",
	} {
		if !has(string(out), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// What Dill does by itself is left out.
	for _, unsaid := range []string{"readOnly = false", `protocol = "tcp"`, "required = true"} {
		if strings.Contains(string(out), unsaid) {
			t.Errorf("%q in:\n%s", unsaid, out)
		}
	}
}
