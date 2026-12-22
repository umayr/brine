//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNetworkModesRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dillnm%d", time.Now().UnixNano())
	fixed := stack + "-fixed"
	isolated := stack + "_isolated"
	file := filepath.Join(t.TempDir(), "compose.pkl")

	networkID := func(name string) string {
		out, err := runEngineRaw(t, env.engine, "network", "inspect", "--format", "{{.Id}}", name)
		if err != nil {
			return ""
		}
		return out
	}
	t.Cleanup(func() {
		for _, n := range []string{fixed, isolated} {
			if networkID(n) != "" {
				runEngineRaw(t, env.engine, "network", "rm", n)
			}
		}
	})
	cleanupStack(t, bin, file, stack)

	multi := true
	if env.engine == "podman" {
		v := runEngine(t, env.engine, "version", "--format", "{{.Server.Version}}")
		if major, _, _ := strings.Cut(v, "."); major < "5" && len(major) == 1 {
			multi = false
		}
	}
	appNets := `new NetworkAttachment { network = "default" }
        new NetworkAttachment { network = "fixed" }`
	if !multi {
		appNets = `new NetworkAttachment { network = "fixed" }`
	}
	body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  networks {
    new Network { name = "fixed"; engineName = %q }
    new Network { name = "isolated"; internal = true }
  }
  services {
    ["hostsvc"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networkMode = "host"
    }
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks = new Listing {
        %s
      }
    }
    ["peer"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
    }
    ["solo"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks = new Listing { new NetworkAttachment { network = "fixed" } }
    }
    ["iso"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks = new Listing { new NetworkAttachment { network = "isolated" } }
    }
  }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine, fixed, appNets)
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	const services = 5
	dill := func(args ...string) (string, error) {
		out, err := exec.Command(bin, append([]string{"-f", file, "--timeout", testTimeout()}, args...)...).CombinedOutput()
		return string(out), err
	}
	container := func(service string) string { return stack + "_" + service }
	resolves := func(from, name string) bool {
		for _, q := range []string{name + ".", name} {
			out, _ := runEngineRaw(t, env.engine, "exec", from, "nslookup", q)
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "Name:") {
					return true
				}
			}
		}
		return false
	}
	resolvesEventually := func(from, name string) bool {
		for i := 0; i < 15; i++ {
			if resolves(from, name) {
				return true
			}
			time.Sleep(time.Second)
		}
		format := `{{range $n, $e := .NetworkSettings.Networks}}{{$n}} aliases={{$e.Aliases}} dns={{$e.DNSNames}} ip={{$e.IPAddress}}; {{end}}`
		for _, c := range []string{from, container("app")} {
			out, _ := runEngineRaw(t, env.engine, "inspect", "--format", format, c)
			t.Logf("networks of %s: %s", c, out)
		}
		out, _ := runEngineRaw(t, env.engine, "network", "inspect", stack)
		t.Logf("network %s: %s", stack, out)
		return false
	}
	attachedTo := func(c string) string {
		return strings.TrimSpace(runEngine(t, env.engine, "inspect", "--format", `{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}`, c))
	}

	// A pre-existing network with the fixed name but no Dill labels is refused
	// before anything is created, and is left alone.
	runEngine(t, env.engine, "network", "create", fixed)
	foreignID := networkID(fixed)
	for _, cmd := range []string{"plan", "up"} {
		out, err := dill(cmd)
		if err == nil || !strings.Contains(out, fixed) || !strings.Contains(out, "not owned") {
			t.Fatalf("%s over a foreign network: err=%v\n%s", cmd, err, out)
		}
	}
	if names := stackContainerNames(t, env.engine, stack); names != "" || networkID(isolated) != "" || networkID(stack) != "" || networkID(fixed) != foreignID {
		t.Fatalf("refusal mutated the engine: containers=%q", names)
	}
	runEngine(t, env.engine, "network", "rm", fixed)

	out, _ := dill("plan")
	if !strings.Contains(out, "create managed network "+fixed) || !strings.Contains(out, "create managed internal network "+isolated) {
		t.Fatalf("plan output:\n%s", out)
	}
	if networkID(fixed) != "" || networkID(isolated) != "" {
		t.Fatal("plan created a network")
	}
	if out, err := dill("up"); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}

	// Fixed engine name carries the dill ownership labels; internal is honoured.
	if got := runEngine(t, env.engine, "network", "inspect", "--format", `{{index .Labels "dill.managed"}}/{{index .Labels "dill.stack"}}/{{index .Labels "dill.network"}}`, fixed); got != "true/"+stack+"/fixed" {
		t.Fatalf("fixed network labels: %q", got)
	}
	if networkID(stack+"_fixed") != "" {
		t.Fatal("the prefixed name was created for a fixed engineName")
	}
	if got := runEngine(t, env.engine, "network", "inspect", "--format", "{{.Internal}}", isolated); got != "true" {
		t.Fatalf("isolated network internal = %q", got)
	}
	if got := runEngine(t, env.engine, "network", "inspect", "--format", "{{.Internal}}", fixed); got != "false" {
		t.Fatalf("fixed network internal = %q", got)
	}

	// Host mode: the container uses the host network namespace and has no ports.
	if got := runEngine(t, env.engine, "inspect", "--format", "{{.HostConfig.NetworkMode}}", container("hostsvc")); got != "host" {
		t.Fatalf("hostsvc network mode = %q", got)
	}
	if got := runEngine(t, env.engine, "inspect", "--format", "{{len .NetworkSettings.Ports}}", container("hostsvc")); got != "0" {
		t.Fatalf("hostsvc has ports: %q", got)
	}
	if got := attachedTo(container("hostsvc")); got != "host" {
		t.Fatalf("hostsvc networks = %q", got)
	}

	// default + declared attachment: app is on the implicit network and resolves by service name.
	if got := attachedTo(container("iso")); got != isolated {
		t.Fatalf("iso networks = %q", got)
	}
	if got := attachedTo(container("solo")); got != fixed {
		t.Fatalf("solo networks = %q", got)
	}
	if multi {
		got := attachedTo(container("app"))
		if !strings.Contains(got, fixed) || !strings.Contains(got, stack+" ") && !strings.HasSuffix(got, stack) {
			t.Fatalf("app networks = %q", got)
		}
		if !resolvesEventually(container("peer"), "app") {
			t.Fatal("peer cannot resolve app by service name on the default network")
		}
		if !resolvesEventually(container("app"), "solo") {
			t.Fatal("app cannot resolve solo on the fixed network")
		}
		if resolves(container("peer"), "solo") {
			t.Fatal("peer resolved solo across networks")
		}
	} else if got := attachedTo(container("app")); got != fixed {
		t.Fatalf("app networks = %q", got)
	}

	// Reuse: unchanged config is a noop and reuses both networks and containers.
	ids := map[string]string{fixed: networkID(fixed), isolated: networkID(isolated)}
	cids := map[string]string{}
	for _, s := range []string{"hostsvc", "app", "peer", "solo", "iso"} {
		cids[s] = runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container(s))
	}
	assertNoopPlan(t, bin, file, services)
	if out, err := dill("up"); err != nil {
		t.Fatalf("second up: %v\n%s", err, out)
	}
	for s, id := range cids {
		if got := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container(s)); got != id {
			t.Fatalf("%s was replaced by an unchanged up", s)
		}
	}

	// down never deletes networks; re-up reuses them by identity.
	out, _ = dill("down")
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("down left containers: %s\n%s", names, out)
	}
	for n, id := range ids {
		if networkID(n) != id {
			t.Fatalf("down deleted or replaced network %s:\n%s", n, out)
		}
	}
	if out, err := dill("up"); err != nil {
		t.Fatalf("re-up: %v\n%s", err, out)
	}
	for n, id := range ids {
		if networkID(n) != id {
			t.Fatalf("re-up replaced network %s", n)
		}
	}
	assertNoopPlan(t, bin, file, services)
}
