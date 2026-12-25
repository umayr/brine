package importer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestPortForms(t *testing.T) {
	for written, want := range map[string][]string{
		`80`:                {"target = 80; published = 0"},
		`"80"`:              {"target = 80; published = 0"},
		`"53/udp"`:          {`target = 53; published = 0; protocol = "udp"`},
		`"127.0.0.1::80"`:   {`target = 80; published = 0; hostIp = "127.0.0.1"`},
		`"8000-8001:80-81"`: {"target = 80; published = 8000", "target = 81; published = 8001"},
		`"3000-3001"`:       {"target = 3000; published = 0", "target = 3001; published = 0"},
		`{target: 80}`:      {"target = 80; published = 0"},
		`{target: 80, published: "8080", host_ip: 127.0.0.1, protocol: udp, mode: host, name: web, app_protocol: http}`: {`target = 80; published = 8080; hostIp = "127.0.0.1"; protocol = "udp"`},
		`{target: 80, published: 8080}`:       {"target = 80; published = 8080"},
		`{target: 80, published: "${P:-80}"}`: {"target = 80; published = (let"},
	} {
		out, err := convertService(t, "    ports:\n      - "+written+"\n")
		if err != nil {
			t.Errorf("%s: %v", written, err)
			continue
		}
		for _, w := range want {
			if !strings.Contains(out, "new Port { "+w) {
				t.Errorf("%s: want %s\n%s", written, w, out)
			}
		}
		if n := strings.Count(out, "new Port"); n != len(want) {
			t.Errorf("%s: %d ports, want %d", written, n, len(want))
		}
	}
	for _, refused := range []string{
		`"8000-8010:80"`, `"8000-8001:80-82"`, `"81-80"`, `"1-65535"`, `"0"`, `"080"`, `"80/sctp"`, `"[::1]:80:80"`, `"example.org:80:80"`,
		`"127.0.0.1:80"`, `"1:2:3:4"`, `""`, `true`, `{published: 80}`, `{target: 80, extra: 1}`, `{target: [80]}`,
	} {
		if _, err := convertService(t, "    ports:\n      - "+refused+"\n"); err == nil || !strings.Contains(err.Error(), "compose line 5") {
			t.Errorf("%s: %v", refused, err)
		}
	}
}

// What Compose takes from its own environment is a variable of the stack, which
// has no value until somebody gives it one.
func TestUnsetEnvironmentIsAVariable(t *testing.T) {
	for _, body := range []string{"      - API_KEY\n", "      API_KEY:\n"} {
		out, err := report(t, "services:\n  a:\n    image: a\n    environment:\n"+body, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Variables) != 1 || out.Variables[0].Name != "API_KEY" || !strings.Contains(string(out.Pkl), `["API_KEY"] = read("env:API_KEY")`) {
			t.Errorf("%q: %+v\n%s", body, out.Variables, out.Pkl)
		}
	}
}

func TestHomeFolderIsAskedFor(t *testing.T) {
	for _, opts := range []Options{{}, {PinVolumes: true, Project: "p", ProjectDir: "/srv/app"}} {
		out, err := report(t, mountsCompose("~/data"), opts)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Variables) != 1 || out.Variables[0].Name != homeVariable || !strings.Contains(strings.Join(out.Notes, "\n"), "~/data is in the home folder") {
			t.Errorf("%+v %q", out.Variables, out.Notes)
		}
	}
}

func TestLinksAreDependencies(t *testing.T) {
	out, err := report(t, "services:\n  a:\n    image: a\n    links: [b, 'c:cache']\n    depends_on: {b: {condition: service_healthy}}\n  b:\n    image: b\n    healthcheck: {test: x}\n  c:\n    image: c\n", Options{})
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(out.Notes, "\n")
	if !strings.Contains(notes, "a: links on line 4 is left out") || !strings.Contains(notes, "Where the app uses cache, write c") {
		t.Errorf("%s", notes)
	}
	if recipe := string(out.Pkl); strings.Count(recipe, "healthy") != 1 || !strings.Contains(recipe, `["c"]`) {
		t.Errorf("%s", recipe)
	}
	_, err = report(t, "services:\n  a:\n    image: a\n    links: [gone]\n", Options{})
	var problems Problems
	if !errors.As(err, &problems) || len(problems) != 1 || problems[0].Field != "links" || problems[0].Line != 4 {
		t.Errorf("%v", err)
	}
}

// What a recipe cannot say and loses nothing is left out with a note, and the
// rest is converted into a recipe Dill takes.
func TestLeftOutIsSaid(t *testing.T) {
	const input = `version: 3.8
services:
  web:
    image: nginx
    x-owner: me
    expose: ["80"]
    profiles: [debug]
    entrypoint: /entry --name "a b"
    ports: ["8000-8001:80-81", 9000]
    environment: [MODE=x]
    networks:
      front: {priority: 5}
    logging: {driver: syslog, options: {tag: x}}
    healthcheck: {test: [CMD, x], start_interval: 1s}
    deploy:
      replicas: 2
      restart_policy: {condition: any}
      resources: {limits: {memory: 64m, pids: 5}}
networks:
  front: {attachable: true}
`
	out, err := report(t, input, Options{Name: "s"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"networks.front.attachable on line 20", "web: x-owner on line 5", "web: expose on line 6",
		"web: profiles on line 7 is left out: this service is always deployed with the others.",
		"web: networks.front.priority on line 12", "web: logging on line 13", "web: healthcheck.start_interval on line 14",
		"web: deploy.replicas on line 16 is left out: Dill runs one container of a service.",
		"web: deploy.restart_policy on line 17", "web: deploy.resources.limits.pids on line 18",
	} {
		if !slices.ContainsFunc(out.Notes, func(n string) bool { return strings.Contains(n, want) }) {
			t.Errorf("no note %q in:\n%s", want, strings.Join(out.Notes, "\n"))
		}
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out.Pkl, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.Pkl)
	}
	web := cfg.Services["web"]
	ports, err := config.NormalizePorts(web.Ports)
	if err != nil || len(ports) != 3 || !slices.Equal(web.Entrypoint, []string{"/entry", "--name", "a b"}) {
		t.Errorf("%v %+v %q", err, ports, web.Entrypoint)
	}
}

// What holds data, or decides what runs and who can reach it, is never left out.
func TestNeverLeftOut(t *testing.T) {
	for _, body := range []string{
		"build: .", "secrets: [a]", "configs: [a]", "volumes_from: [b]", "extends: {service: b}", "env_file: x", "ipc: host", "uts: host",
		"userns_mode: host", "cgroup_parent: x", "use_api_socket: true", "security_opt: [seccomp=x]", "post_start: [{command: x}]", "unknown: 1",
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || !strings.Contains(err.Error(), "compose line 4") {
			t.Errorf("%s: %v", body, err)
		}
	}
}
