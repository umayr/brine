package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func report(t *testing.T, input string, opts Options) (Result, error) {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	return ConvertReport(strings.NewReader(input), schema, opts)
}

// The texts are those `docker compose config` of compose-go v2.18.0 prints.
func TestNumbersAndBooleansBecomeTheTextComposePasses(t *testing.T) {
	cases := []struct{ written, passed string }{
		{"1000", "1000"}, {"1.10", "1.1"}, {"1.0", "1"}, {"0777", "511"}, {"1_000", "1000"},
		{"007", "7"}, {"08", "8"}, {"0x1F", "31"}, {"1e3", "1000"}, {".5", "0.5"}, {"+5", "5"},
		{"100000000.0", "1e+08"}, {"yes", "yes"}, {"OFF", "OFF"}, {"True", "true"}, {"false", "false"},
		{`"1.10"`, "1.10"}, {"!!str 5", "5"},
	}
	for _, c := range cases {
		out, err := report(t, "services:\n  a:\n    image: a\n    environment:\n      V: "+c.written+"\n    labels:\n      l: "+c.written+"\n", Options{})
		if err != nil {
			t.Errorf("%s: %v", c.written, err)
			continue
		}
		recipe := string(out.Pkl)
		if !strings.Contains(recipe, fmt.Sprintf(`["V"] = %q`, c.passed)) || !strings.Contains(recipe, fmt.Sprintf(`["l"] = %q`, c.passed)) {
			t.Errorf("%s: want %q:\n%s", c.written, c.passed, recipe)
		}
		changed := c.passed != strings.Trim(strings.TrimPrefix(c.written, "!!str "), `"`)
		if noted := slices.ContainsFunc(out.Notes, func(n string) bool { return strings.Contains(n, "V") }); noted != changed {
			t.Errorf("%s: note %v, want %v: %q", c.written, noted, changed, out.Notes)
		}
	}
	for _, refused := range []string{".nan", ".inf", "2023-01-02", "", "null", "[1]"} {
		if _, err := report(t, "services:\n  a:\n    image: a\n    environment:\n      V: "+refused+"\n", Options{}); err == nil {
			t.Errorf("%q accepted", refused)
		}
	}
	// Compose refuses numbers here.
	for _, body := range []string{"command: [sleep, 5]", "user: 1000"} {
		if _, err := report(t, "services:\n  a:\n    image: a\n    "+body+"\n", Options{}); err == nil {
			t.Errorf("%q accepted", body)
		}
	}
}

func mountsCompose(source string) string {
	return "services:\n  a:\n    image: a\n    volumes: [\"" + source + ":/d\"]\n"
}

func TestRelativeBinds(t *testing.T) {
	running := Options{PinVolumes: true, Project: "p", ProjectDir: "/srv/app"}
	for _, c := range []struct {
		source      string
		fresh, kept string // "" when refused
	}{
		{"./data", "./data", "/srv/app/data"},
		{"./data/", "./data", "/srv/app/data"},
		{"./a/./b//c", "./a/b/c", "/srv/app/a/b/c"},
		{".", "", "/srv/app"},
		{"..", "", "/srv"},
		{"../shared", "", "/srv/shared"},
		{"./a/../../b", "", "/srv/b"},
		{"~/data", "", ""},
		{"data/x", "", ""},
	} {
		for _, side := range []struct {
			opts Options
			want string
		}{{Options{}, c.fresh}, {running, c.kept}} {
			// A bare name is a volume, not a path, in the short form.
			input := "services:\n  a:\n    image: a\n    volumes:\n      - {type: bind, source: \"" + c.source + "\", target: /d, bind: {create_host_path: false}}\n"
			out, err := report(t, input, side.opts)
			if side.want == "" {
				if err == nil {
					t.Errorf("%s running=%v accepted:\n%s", c.source, side.opts.PinVolumes, out.Pkl)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s running=%v: %v", c.source, side.opts.PinVolumes, err)
				continue
			}
			if !strings.Contains(string(out.Pkl), `source = "`+side.want+`"`) {
				t.Errorf("%s running=%v: want %s:\n%s", c.source, side.opts.PinVolumes, side.want, out.Pkl)
			}
			// A path on the host is always shown resolved.
			if side.opts.PinVolumes && !strings.Contains(strings.Join(out.Notes, "\n"), side.want) {
				t.Errorf("%s: resolved path not shown: %q", c.source, out.Notes)
			}
		}
	}

	out, err := report(t, mountsCompose("./data"), Options{})
	if err != nil || !slices.Equal(out.Folders, []string{"./data"}) {
		t.Errorf("folders: %q %v", out.Folders, err)
	}
	_, err = report(t, mountsCompose("./data"), Options{PinVolumes: true, Project: "p"})
	var problems Problems
	if !errors.As(err, &problems) || len(problems) != 1 || !strings.Contains(problems[0].Message, "folder") {
		t.Errorf("a running stack without its folder: %v", err)
	}
	for _, folder := range []string{"srv/app", "~/app", "/srv/../etc", "/srv/${X}"} {
		opts := running
		opts.ProjectDir = folder
		if _, err := report(t, mountsCompose("./data"), opts); err == nil {
			t.Errorf("folder %q accepted", folder)
		}
	}
}

// mountSource evaluates a recipe with one mount and returns its source.
func mountSource(t *testing.T, pkl, recipe string, env ...string) (string, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "recipe.pkl")
	if err := os.WriteFile(file, []byte(recipe), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := evalWith(t, pkl, file, env...)
	if err != nil {
		return "", string(out)
	}
	var got struct {
		Config struct {
			Services map[string]struct{ Mounts []struct{ Source string } }
		}
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	return got.Config.Services["a"].Mounts[0].Source, ""
}

func TestVariableMountSources(t *testing.T) {
	pkl := pinnedPkl(t)
	running := Options{PinVolumes: true, Project: "p", ProjectDir: "/srv/app"}
	unknown := Options{PinVolumes: true, Project: "p"}
	for _, c := range []struct {
		opts          Options
		source, value string
		want, fails   string
	}{
		{Options{}, "${D}", "/mnt/media/", "/mnt/media", ""},
		{Options{}, "${D}/tv", "/mnt//media/", "/mnt/media/tv", ""},
		{Options{}, "${D:-./config}/a", "", "./config/a", ""},
		{Options{}, "./config/${D}", "a", "./config/a", ""},
		{running, "${D:-./config}", "", "/srv/app/config", ""},
		{running, "./config/${D}", "a", "/srv/app/config/a", ""},
		{running, "${D}", "/mnt/x", "/mnt/x", ""},
		{Options{}, "${D}", "media", "", "must be a path"},
		{Options{}, "${D}", "", "", "must be a path"},
		{Options{}, "${D}/tv", "/a/..", "", ".."},
		{Options{}, "./c/${D}", "../../etc", "", ".."},
		{unknown, "${D}", "./x", "", "full path"},
		{Options{}, "${D:?set D}", "", "", "set D"},
	} {
		out, err := report(t, mountsCompose(c.source), c.opts)
		if err != nil {
			t.Errorf("%s: %v", c.source, err)
			continue
		}
		got, failure := mountSource(t, pkl, string(out.Pkl), "D="+c.value)
		if got != c.want || (c.fails == "") != (failure == "") || !strings.Contains(failure, c.fails) {
			t.Errorf("%s with D=%q: %q %s", c.source, c.value, got, failure)
		}
	}
	for _, source := range []string{"${D}", "${D}/x"} {
		out, err := report(t, mountsCompose(source), Options{VariablePrefix: "BRINE_VAR_"})
		if err != nil {
			t.Fatal(err)
		}
		got, failure := mountSource(t, pkl, string(out.Pkl), "BRINE_VAR_D=/mnt")
		if !strings.HasPrefix(got, "/mnt") || len(out.Variables) != 1 || out.Variables[0].Name != "D" {
			t.Errorf("prefixed %s: %q %s %v", source, got, failure, out.Variables)
		}
	}
}

func TestVariablePorts(t *testing.T) {
	pkl := pinnedPkl(t)
	out, err := report(t, "services:\n  a:\n    image: a\n    ports: [\"${IP:-}:${P:-8080}:80\", \"${IP2:-127.0.0.1}:53:${T}/udp\"]\n", Options{})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "recipe.pkl")
	if err := os.WriteFile(file, out.Pkl, 0o600); err != nil {
		t.Fatal(err)
	}
	type port struct {
		Target, Published int
		HostIP            *string `json:"hostIp"`
		Protocol          string
	}
	ports := func(env ...string) ([]port, string) {
		raw, err := evalWith(t, pkl, file, env...)
		if err != nil {
			return nil, string(raw)
		}
		var got struct {
			Config struct {
				Services map[string]struct{ Ports []port }
			}
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got.Config.Services["a"].Ports, ""
	}
	got, failure := ports("T=5353")
	if failure != "" || got[0].Published != 8080 || got[0].HostIP != nil || got[1].Target != 5353 || got[1].Protocol != "udp" || *got[1].HostIP != "127.0.0.1" {
		t.Errorf("defaults: %+v %s", got, failure)
	}
	got, failure = ports("T=53", "P=9000", "IP=10.0.0.2")
	if failure != "" || got[0].Published != 9000 || *got[0].HostIP != "10.0.0.2" {
		t.Errorf("values: %+v %s", got, failure)
	}
	for _, env := range [][]string{{}, {"T=eighty"}, {"T="}, {"T=53", "P=70000"}, {"T=53", "P=80-90"}, {"T=53", "IP=nowhere"}} {
		if got, failure := ports(env...); failure == "" {
			t.Errorf("%v accepted: %+v", env, got)
		}
	}
}

func TestAnchorsMergesAndExtensions(t *testing.T) {
	const input = `x-common: &common
  restart: unless-stopped
  user: "1000"
  environment: &env
    TZ: UTC
    A: common
x-more: &more
  user: "2000"
  working_dir: /more
services:
  one:
    <<: [*common, *more]
    image: one
  two:
    <<: *common
    image: two
    user: "3000"
    environment:
      <<: *env
      A: own
`
	out, err := report(t, input, Options{})
	if err != nil {
		t.Fatal(err)
	}
	one, two, found := strings.Cut(string(out.Pkl), `["two"]`)
	if !found {
		t.Fatal(string(out.Pkl))
	}
	for service, wants := range map[string][]string{
		one: {`user = "1000"`, `workingDir = "/more"`, `["A"] = "common"`, `["TZ"] = "UTC"`},
		two: {`user = "3000"`, `["A"] = "own"`, `["TZ"] = "UTC"`},
	} {
		for _, want := range wants {
			if !strings.Contains(service, want) {
				t.Errorf("missing %s in:\n%s", want, service)
			}
		}
	}
	if strings.Contains(string(out.Pkl), "working_dir") || strings.Contains(two, "/more") {
		t.Error(string(out.Pkl))
	}
}

func TestAliasBombsAndCyclesAreRefused(t *testing.T) {
	bomb := "x-0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 9; i++ {
		bomb += fmt.Sprintf("x-%d: &a%d [%s]\n", i, i, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 10), ", "))
	}
	large := "x-0: &a " + strings.Repeat("y", 500_000) + "\nx-1: [*a, *a, *a, *a, *a]\n"
	for name, input := range map[string]string{
		"nodes":                bomb + "services: {a: {image: a}}\n",
		"text":                 large + "services: {a: {image: a}}\n",
		"cycle":                "x-a: &a {b: *a}\nservices: {a: {image: a}}\n",
		"merge cycle":          "x-a: &a {<<: *a}\nservices: {a: {image: a}}\n",
		"deep":                 "x-a: " + strings.Repeat("[", 40) + strings.Repeat("]", 40) + "\nservices: {a: {image: a}}\n",
		"merge of a list item": "services: {a: {image: a, <<: [x]}}\n",
	} {
		if _, err := report(t, input, Options{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestDisabledHealthcheck(t *testing.T) {
	pkl := pinnedPkl(t)
	for _, check := range []string{"{disable: true}", "{test: [NONE]}", "{disable: true, test: [CMD, x], interval: 5s}"} {
		out, err := report(t, "services:\n  a:\n    image: a\n    healthcheck: "+check+"\n", Options{Engine: "podman", Name: "s"})
		if err != nil || !strings.Contains(string(out.Pkl), "test = new NoTest {}") || strings.Contains(string(out.Pkl), "interval") {
			t.Errorf("%s: %v\n%s", check, err, out.Pkl)
			continue
		}
		file := filepath.Join(t.TempDir(), "recipe.pkl")
		if err := os.WriteFile(file, out.Pkl, 0o600); err != nil {
			t.Fatal(err)
		}
		if raw, err := evalWith(t, pkl, file); err != nil {
			t.Errorf("%s: %s", check, raw)
		}
	}
	// disable: false on its own leaves the image's check.
	out, err := report(t, "services:\n  a:\n    image: a\n    healthcheck: {disable: false}\n", Options{})
	if err != nil || strings.Contains(string(out.Pkl), "healthcheck") {
		t.Errorf("disable false: %v\n%s", err, out.Pkl)
	}
	_, err = report(t, "services:\n  a:\n    image: a\n    healthcheck: {disable: true}\n  b:\n    image: b\n    depends_on: {a: {condition: service_healthy}}\n", Options{})
	if err == nil {
		t.Error("waiting on a disabled healthcheck accepted")
	}
}

func TestDeployResourceLimits(t *testing.T) {
	service := func(body string) string { return "services:\n  a:\n    image: a\n" + body }
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"deploy alone": {"    deploy: {resources: {limits: {cpus: \"1.50\", memory: 768M}}}\n", []string{"memLimit = 768.mib", "cpus = 1.5\n"}},
		"a number":     {"    deploy: {resources: {limits: {cpus: 0.5}}}\n", []string{"cpus = 0.5\n"}},
		"the same twice": {"    mem_limit: 1g\n    cpus: 2\n    deploy: {resources: {limits: {cpus: \"2.0\", memory: 1024M}}}\n",
			[]string{"memLimit = 1.gib", "cpus = 2\n"}},
		"one each": {"    mem_limit: 1g\n    deploy: {resources: {limits: {cpus: \"2\"}}}\n", []string{"memLimit = 1.gib", "cpus = 2\n"}},
	} {
		out, err := report(t, service(c.body), Options{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, want := range c.want {
			if strings.Count(string(out.Pkl), want) != 1 {
				t.Errorf("%s: want %q once:\n%s", name, want, out.Pkl)
			}
		}
	}
	for name, c := range map[string]struct{ body, message string }{
		"memory differs":  {"    mem_limit: 1g\n    deploy: {resources: {limits: {memory: 2g}}}\n", "differ"},
		"cpus differ":     {"    cpus: 2\n    deploy: {resources: {limits: {cpus: \"1\"}}}\n", "differ"},
		"memory a number": {"    deploy: {resources: {limits: {memory: 1073741824}}}\n", "string"},
		"too little":      {"    deploy: {resources: {limits: {memory: 1m}}}\n", "6m"},
		"no cpu":          {"    deploy: {resources: {limits: {cpus: \"0\"}}}\n", "at least"},
		"variable":        {"    deploy: {resources: {limits: {memory: \"${M}\"}}}\n", "interpolation"},
		"pids":            {"    deploy: {resources: {limits: {pids: 5}}}\n", "unsupported"},
		"reservations":    {"    deploy: {resources: {reservations: {memory: 1g}}}\n", "unsupported"},
		"replicas":        {"    deploy: {replicas: 2, resources: {limits: {memory: 1g}}}\n", "unsupported"},
		"restart policy":  {"    deploy: {restart_policy: {condition: any}}\n", "unsupported"},
		"empty":           {"    deploy: {}\n", "without resources"},
	} {
		_, err := report(t, service(c.body), Options{})
		var problems Problems
		if !errors.As(err, &problems) || len(problems) != 1 || !strings.Contains(problems[0].Message, c.message) || problems[0].Line == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}
