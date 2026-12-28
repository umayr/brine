//go:build integration

package main

// Apps that share one container's network, brought back by a real Brine after
// their engine restarts and after that one restarts alone. The engine is one in
// a container of its own, which dill/scripts/qualify-reboot.sh starts.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

type sharing struct {
	t                   *testing.T
	kind, socket, outer string
	url                 string
}

const (
	sharingStack = "shared"
	sharingToken = "synthetic-test-token"
)

func (s *sharing) try(args ...string) (string, error) {
	out, err := exec.Command("docker", append([]string{"--host", s.socket}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (s *sharing) engine(args ...string) string {
	s.t.Helper()
	out, err := s.try(args...)
	if err != nil {
		s.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// inside runs a script on the machine whose engine it is.
func (s *sharing) inside(script string) string {
	s.t.Helper()
	out, err := exec.Command("docker", "--host", "unix:///var/run/docker.sock", "exec", s.outer, "sh", "-ec", script).CombinedOutput()
	if err != nil {
		s.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *sharing) eventually(within time.Duration, what string, check func() error) {
	s.t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(500 * time.Millisecond) {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			all, _ := s.try("ps", "-a")
			s.t.Fatalf("%s: %v\n%s", what, err, all)
		}
	}
}

// answers waits until the engine does, and lets the test's user at its socket.
func (s *sharing) answers() {
	s.t.Helper()
	s.eventually(time.Minute, "the engine answers", func() error {
		_ = exec.Command("docker", "--host", "unix:///var/run/docker.sock", "exec", s.outer, "chmod", "666", strings.TrimPrefix(s.socket, "unix://")).Run()
		_, err := s.try("ps")
		return err
	})
}

// reboot restarts the machine of the engine. A Podman's containers are started
// by its own boot unit, here without systemd.
func (s *sharing) reboot() {
	s.t.Helper()
	if out, err := exec.Command("docker", "--host", "unix:///var/run/docker.sock", "restart", s.outer).CombinedOutput(); err != nil {
		s.t.Fatal(string(out))
	}
	s.answers()
	if s.kind == "podman" {
		s.inside(`$(sed -n 's/^ExecStart=//p' /usr/lib/systemd/system/podman-restart.service | sed 's/\$LOGGING//') || true`)
	}
}

func (s *sharing) name(service string) string { return sharingStack + "_" + service }

func (s *sharing) state(service string) string {
	s.t.Helper()
	return s.engine("inspect", "--format", "{{.State.Status}}", s.name(service))
}

// shares reports how a service is not on the network of vpn, or nil.
func (s *sharing) shares(service string) error {
	owner, err := s.try("exec", s.name("vpn"), "readlink", "/proc/self/ns/net")
	if err != nil {
		return fmt.Errorf("vpn: %s", owner)
	}
	own, err := s.try("exec", s.name(service), "readlink", "/proc/self/ns/net")
	if err != nil || own != owner {
		return fmt.Errorf("%s is in %q, vpn in %q", service, own, owner)
	}
	// Through it: what only vpn serves answers.
	if got, err := s.try("exec", s.name(service), "wget", "-qO-", "-T", "3", "http://127.0.0.1:8080/index.html"); err != nil || got != "owner" {
		return fmt.Errorf("%s reaches vpn: %v: %q", service, err, got)
	}
	return nil
}

func (s *sharing) all(services ...string) func() error {
	return func() error {
		for _, service := range services {
			if err := s.shares(service); err != nil {
				return err
			}
		}
		return nil
	}
}

func (s *sharing) post(path string, body any) {
	s.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, s.url+path, bytes.NewReader(raw))
	if err != nil {
		s.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+sharingToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Timeout: 3 * time.Minute}).Do(request)
	if err != nil {
		s.t.Fatal(path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode >= 300 {
		s.t.Fatalf("%s: %s: %s", path, response.Status, answer)
	}
}

// brine starts the binary under test on the engine.
func (s *sharing) brine(binary, data string) {
	s.t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	listener.Close()
	s.url = "http://127.0.0.1:" + port
	log := &bytes.Buffer{}
	cmd := exec.Command(binary, "--data-dir", data, "--bind", "127.0.0.1", "--port", port, "--engine", s.kind, "--engine-socket", s.socket)
	cmd.Env = append(os.Environ(), "BRINE_API_TOKEN="+sharingToken, "BRINE_AUTH_PASSWORD=synthetic-test-password")
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		if s.t.Failed() {
			s.t.Log(log.String())
		}
	})
	s.eventually(time.Minute, "Brine answers", func() error {
		response, err := http.Get(s.url + "/api/health")
		if err == nil {
			response.Body.Close()
		}
		return err
	})
}

func TestSharedNetworkComesBack(t *testing.T) {
	kind, socket, _ := strings.Cut(os.Getenv("BRINE_TEST_SHARED"), " ")
	outer, binary := os.Getenv("BRINE_TEST_SHARED_OUTER"), os.Getenv("BRINE_TEST_SHARED_BINARY")
	if socket == "" || outer == "" || binary == "" {
		t.Skip("run dill/scripts/qualify-reboot.sh")
	}
	s := &sharing{t: t, kind: kind, socket: socket, outer: outer}
	s.answers()
	s.engine("load", "-i", os.Getenv("BRINE_TEST_SHARED_IMAGE"))
	// Brine keeps no data under /tmp.
	data, err := os.MkdirTemp(os.Getenv("BRINE_TEST_SHARED_DIR"), "brine-")
	if err != nil {
		t.Fatal(err)
	}
	s.brine(binary, data)

	const loop = `trap exit TERM; while :; do sleep 1; done`
	// vpn cannot start when its engine comes back, so the engine fails to start
	// the sharers and does not try again. On Docker the runtime that the script
	// gives that engine refuses vpn while a file is there. A Podman boot unit
	// starts only containers that restart "always", and there vpn's folder is
	// late.
	held := os.Getenv("BRINE_TEST_SHARED_DIR") + "/owner-late"
	restart, late, hold, release := "unless-stopped", "", "touch "+held, "rm "+held
	if kind == "podman" {
		s.inside("mkdir -p /mnt/late")
		restart, late = "always", `mounts { ["/late"] { bind = "/mnt/late" } }`
		hold, release = "rmdir /mnt/late", "mkdir -p /mnt/late"
	}
	service := func(script, more string) string {
		return fmt.Sprintf(`{ image = "docker.io/library/busybox:1.36"; restart = %q; stopGracePeriod = 1.s; command { "sh"; "-c"; %q }; %s }`, restart, script, more)
	}
	sharer := service(loop, `network { service = "vpn" }`)
	s.post("/api/stacks", map[string]string{"name": sharingStack, "pkl_content": `amends "` + host.SchemaURI() + `"
name = "` + sharingStack + `"
engine = "` + kind + `"
services {
  ["vpn"] ` + service(`mkdir -p /www; echo owner > /www/index.html; httpd -p 8080 -h /www; `+loop, `environment { ["BRINE_LATE_OWNER"] = "1" }; `+late) + `
  ["downloader"] ` + sharer + `
  ["indexer"] ` + sharer + `
}
`})
	s.post("/api/stacks/local/"+sharingStack+"/up", map[string]any{})
	s.eventually(30*time.Second, "deployed", s.all("downloader", "indexer"))

	failed := func() {
		t.Helper()
		said := s.engine("inspect", "--format", "{{.State.Status}} {{.State.Error}}", s.name("downloader"))
		if !strings.HasPrefix(said, "exited ") || !strings.Contains(said, "cannot join network") && !strings.Contains(said, "starting some containers") {
			t.Fatal("the engine did not leave downloader down for vpn:", said)
		}
	}
	// lateOwner restarts the engine while vpn cannot start, and starts vpn later.
	lateOwner := func(meanwhile func()) {
		t.Helper()
		s.inside(hold)
		s.reboot()
		meanwhile()
		s.inside(release)
		s.engine("start", s.name("vpn"))
	}
	lateOwner(func() {
		// Nothing is started while vpn does not run.
		failed()
		time.Sleep(20 * time.Second)
		failed()
	})
	s.eventually(3*time.Minute, "Brine starts what waited for vpn", s.all("downloader", "indexer"))

	// One that a person stopped stays so, while the other comes back.
	s.engine("stop", s.name("downloader"))
	if kind == "docker" {
		lateOwner(func() {})
	} else {
		s.engine("restart", s.name("vpn"))
	}
	s.eventually(3*time.Minute, "Brine brings indexer back", s.all("indexer"))
	time.Sleep(30 * time.Second)
	if got := s.state("downloader"); got != "exited" {
		t.Fatal("downloader, which a person stopped, is", got)
	}
	s.engine("start", s.name("downloader"))
	s.eventually(30*time.Second, "both share again", s.all("downloader", "indexer"))

	// Brine has now started them twice, so it pauses before a third time. A
	// deploy starts that count over.
	s.post("/api/stacks/local/"+sharingStack+"/up", map[string]any{})

	// The engine restarts vpn alone, which leaves the others without a network.
	s.engine("restart", s.name("vpn"))
	if err := s.shares("downloader"); err == nil {
		t.Fatal("downloader still shares the network of vpn")
	}
	s.eventually(3*time.Minute, "Brine restarts what lost the network", s.all("downloader", "indexer"))

	// A restart of vpn alone through Brine restarts them before it answers.
	before := s.engine("inspect", "--format", "{{.State.StartedAt}}", s.name("downloader"))
	s.post("/api/containers/"+s.engine("inspect", "--format", "{{.Id}}", s.name("vpn"))+"/restart", nil)
	if err := s.all("downloader", "indexer")(); err != nil {
		t.Fatal("after Brine restarted vpn:", err)
	}
	if after := s.engine("inspect", "--format", "{{.State.StartedAt}}", s.name("downloader")); after == before {
		t.Fatal("downloader was not restarted")
	}
}
