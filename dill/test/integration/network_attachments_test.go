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

func TestNetworkAttachmentsRealEngine(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dillna%d", time.Now().UnixNano())
	external := stack + "-ext"
	managed := stack + "_back"
	file := filepath.Join(t.TempDir(), "compose.pkl")

	networkID := func(name string) string {
		out, err := runEngineRaw(t, env.engine, "network", "inspect", "--format", "{{.Id}}", name)
		if err != nil {
			return ""
		}
		return out
	}
	// Registered before cleanupStack so it runs after the stack is down.
	t.Cleanup(func() {
		for _, n := range []string{managed, external} {
			if networkID(n) != "" {
				runEngineRaw(t, env.engine, "network", "rm", n)
			}
		}
	})
	cleanupStack(t, bin, file, stack)

	// Podman before 5 cannot resolve names across a container's several networks,
	// so Dill rejects multi-network services there; test single attachments instead.
	multi := true
	if env.engine == "podman" {
		v := runEngine(t, env.engine, "version", "--format", "{{.Server.Version}}")
		if major, _, _ := strings.Cut(v, "."); major < "5" && len(major) == 1 {
			multi = false
		}
	}
	layout := multi // true: app and peer attach to both networks
	write := func(appAliases string) {
		t.Helper()
		appBack := `new NetworkAttachment { network = "back"; aliases { "app-back" } }`
		peerBack := `new NetworkAttachment { network = "back" }`
		store := ""
		if !layout {
			appBack, peerBack = "", ""
			store = `["store"] { image = "docker.io/library/busybox:1.36"; command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"); networks = new Listing { new NetworkAttachment { network = "back"; aliases { "app-back" } } } }`
		}
		body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  networks {
    new Network { name = "back" }
    new Network { name = "shared"; ownership = "external"; engineName = %q }
  }
  services {
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks = new Listing {
        %s
        new NetworkAttachment { network = "shared"; aliases { %s } }
      }
    }
    ["peer"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks = new Listing {
        %s
        new NetworkAttachment { network = "shared" }
      }
    }
    %s
    ["legacy"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
    }
  }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine, external, appBack, appAliases, peerBack, store)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dill := func(args ...string) (string, error) {
		out, err := exec.Command(bin, append([]string{"-f", file, "--timeout", testTimeout()}, args...)...).CombinedOutput()
		return string(out), err
	}
	container := func(service string) string { return stack + "_" + service }
	resolves := func(from, name string) bool {
		// busybox nslookup tries search domains before the bare name and may
		// stop there (CI runners carry an upstream search domain), so ask for
		// the rooted name first. It also exits non-zero on Podman even after a
		// successful answer, so judge by the answer itself.
		var outs []string
		for _, q := range []string{name + ".", name} {
			out, _ := runEngineRaw(t, env.engine, "exec", from, "nslookup", q)
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "Name:") {
					return true
				}
			}
			outs = append(outs, out)
		}
		t.Logf("nslookup %s from %s found nothing:\n%s", name, from, strings.Join(outs, "\n"))
		return false
	}
	// Engine DNS (notably aardvark-dns on Podman 4) can lag a container
	// replacement briefly, so positive lookups retry; negative ones do not.
	resolvesEventually := func(from, name string) bool {
		for i := 0; i < 15; i++ {
			if resolves(from, name) {
				return true
			}
			time.Sleep(time.Second)
		}
		// Leave enough engine state in the log to tell a missing alias from a DNS fault.
		format := `{{range $n, $e := .NetworkSettings.Networks}}{{$n}} aliases={{$e.Aliases}} dns={{$e.DNSNames}} ip={{$e.IPAddress}}; {{end}}`
		for _, c := range []string{from, container("app")} {
			out, _ := runEngineRaw(t, env.engine, "inspect", "--format", format, c)
			t.Logf("networks of %s: %s", c, out)
		}
		out, _ := runEngineRaw(t, env.engine, "exec", from, "cat", "/etc/resolv.conf")
		t.Logf("resolv.conf of %s:\n%s", from, out)
		return false
	}
	write(`"svc"`)

	services := 3
	if !multi {
		services = 4
	}
	if !multi {
		// The capability gate fires at plan and up, before anything is created.
		layout = true
		write(`"svc"`)
		for _, cmd := range []string{"plan", "up"} {
			out, err := dill(cmd)
			// The CLI logs the error with escaped quotes, so match the quote-free parts.
			if err == nil || !strings.Contains(out, "network attachments need Podman 5 or newer") || !strings.Contains(out, "app") {
				t.Fatalf("%s: multi-network service not rejected on Podman < 5: err=%v\n%s", cmd, err, out)
			}
		}
		if names := stackContainerNames(t, env.engine, stack); names != "" || networkID(managed) != "" || networkID(stack) != "" {
			t.Fatalf("capability gate created resources: %s", names)
		}
		layout = false
		write(`"svc"`)
	}
	// Missing external network: preflight fails and nothing is created.
	for _, cmd := range []string{"plan", "up"} {
		out, err := dill(cmd)
		if err == nil || !strings.Contains(out, "external network") || !strings.Contains(out, external) || !strings.Contains(out, "does not exist") {
			t.Fatalf("%s with a missing external network: err=%v\n%s", cmd, err, out)
		}
	}
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("preflight created containers: %s", names)
	}
	if networkID(managed) != "" || networkID(stack) != "" || networkID(external) != "" {
		t.Fatal("preflight created a network")
	}

	runEngine(t, env.engine, "network", "create", external)
	externalID := networkID(external)
	// plan exits 1 when changes are pending; only its output matters here.
	out, _ := dill("plan")
	if !strings.Contains(out, "reuse external network "+external) || !strings.Contains(out, "create managed network "+managed) {
		t.Fatalf("plan output:\n%s", out)
	}
	if networkID(managed) != "" {
		t.Fatal("plan created the managed network")
	}

	if out, err := dill("up"); err != nil {
		t.Fatalf("up: %v\n%s", err, out)
	}
	// Dill labelled the managed network and left the external one alone.
	if got := runEngine(t, env.engine, "network", "inspect", "--format", `{{index .Labels "dill.managed"}}/{{index .Labels "dill.stack"}}/{{index .Labels "dill.network"}}`, managed); got != "true/"+stack+"/back" {
		t.Fatalf("managed network labels: %q", got)
	}
	if got := runEngine(t, env.engine, "network", "inspect", "--format", `{{len .Labels}}`, external); got != "0" {
		t.Fatalf("external network was relabelled: %q", got)
	}
	attached := runEngine(t, env.engine, "inspect", "--format", `{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}`, container("app"))
	wantNets := []string{managed, external}
	if !multi {
		wantNets = []string{external}
		if s := runEngine(t, env.engine, "inspect", "--format", `{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}`, container("store")); strings.TrimSpace(s) != managed {
			t.Fatalf("store attachments: %q", s)
		}
	}
	for _, n := range wantNets {
		if !strings.Contains(attached, n) {
			t.Fatalf("app is not attached to %s: %q", n, attached)
		}
	}
	if strings.Contains(attached, stack+" ") {
		t.Fatalf("attached service also joined the implicit stack network: %q", attached)
	}
	if legacy := runEngine(t, env.engine, "inspect", "--format", `{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}`, container("legacy")); strings.TrimSpace(legacy) != stack {
		t.Fatalf("legacy service left the implicit network: %q", legacy)
	}
	// Connectivity by alias from another container on the same networks.
	names := []string{"svc", "app-back", "app"}
	if !multi {
		names = []string{"svc"}
		// The managed-network alias resolves from a foreign container on that network.
		managedPeer := stack + "-managedpeer"
		runEngine(t, env.engine, "run", "-d", "--stop-timeout", "1", "--name", managedPeer, "--network", managed, "docker.io/library/busybox:1.36", "sleep", "300")
		t.Cleanup(func() { runEngineRaw(t, env.engine, "rm", "-f", managedPeer) })
		if !resolvesEventually(managedPeer, "app-back") || !resolvesEventually(managedPeer, "store") {
			t.Fatal("managed network alias or service name does not resolve")
		}
	}
	for _, name := range names {
		if !resolvesEventually(container("peer"), name) {
			t.Fatalf("peer cannot resolve %q", name)
		}
	}
	if resolves(container("legacy"), "svc") {
		t.Fatal("legacy service on the implicit network resolved an alias from an unattached network")
	}
	// A foreign container on the external network resolves the alias too.
	outsider := stack + "-outsider"
	runEngine(t, env.engine, "run", "-d", "--stop-timeout", "1", "--name", outsider, "--network", external, "docker.io/library/busybox:1.36", "sleep", "300")
	t.Cleanup(func() { runEngineRaw(t, env.engine, "rm", "-f", outsider) })
	if !resolvesEventually(outsider, "svc") {
		t.Fatal("external-network container cannot resolve alias")
	}
	// The implicit service-name alias is not injected on the external network.
	if resolves(outsider, "peer") {
		t.Fatal("service name leaked onto the external network")
	}

	// No change means no plan changes and no replacement.
	ids := map[string]string{}
	for _, s := range []string{"app", "peer", "legacy"} {
		ids[s] = runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container(s))
	}
	assertNoopPlan(t, bin, file, services)
	if out, err := dill("up"); err != nil {
		t.Fatalf("second up: %v\n%s", err, out)
	}
	for s, id := range ids {
		if got := runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container(s)); got != id {
			t.Fatalf("%s was replaced by an unchanged up", s)
		}
	}

	// Adding an alias is a field-level change that replaces only that service.
	write(`"svc"; "svc2"`)
	out, _ = dill("plan")
	if !strings.Contains(out, "network."+external) || !strings.Contains(out, "aliases=svc,svc2") {
		t.Fatalf("alias edit not shown field-level:\n%s", out)
	}
	if out, err := dill("up"); err != nil {
		t.Fatalf("alias up: %v\n%s", err, out)
	}
	if !resolvesEventually(container("peer"), "svc2") || runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container("peer")) != ids["peer"] {
		t.Fatal("alias edit did not apply, or replaced an unrelated service")
	}
	assertNoopPlan(t, bin, file, services)

	// down never deletes networks: the external network keeps its identity,
	// and the managed network is retained as before.
	out, _ = dill("down")
	if names := stackContainerNames(t, env.engine, stack); names != "" {
		t.Fatalf("down left containers: %s\n%s", names, out)
	}
	if networkID(external) != externalID {
		t.Fatalf("external network changed or was deleted by down:\n%s", out)
	}
	if networkID(managed) == "" {
		t.Fatal("managed network unexpectedly deleted")
	}
	// Re-up reuses the retained managed network and still reaches the external one.
	if out, err := dill("up"); err != nil {
		t.Fatalf("re-up: %v\n%s", err, out)
	}
	if !resolvesEventually(container("peer"), "svc2") || networkID(external) != externalID {
		t.Fatal("re-up did not reattach to the existing networks")
	}
	assertNoopPlan(t, bin, file, services)
}
