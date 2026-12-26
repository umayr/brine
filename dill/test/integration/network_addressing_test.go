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

	"github.com/umayr/brine/dill/host"
)

// DILL_TEST_PARENT_INTERFACE names a disposable interface of the engine's host,
// such as one made with "ip link add dillt0 type dummy". The subnets used are
// private ones no engine picks by default.
func TestNetworkAddressingRealEngine(t *testing.T) {
	env := integrationEnv(t)
	parent := os.Getenv("DILL_TEST_PARENT_INTERFACE")
	if parent == "" {
		t.Skip("set DILL_TEST_PARENT_INTERFACE to a disposable host interface")
	}
	root := repoRoot(t)
	bin := dillBinary(t, root)
	for n, driver := range []string{"macvlan", "ipvlan", "bridge"} {
		t.Run(driver, func(t *testing.T) {
			stack := fmt.Sprintf("dillip%d", time.Now().UnixNano())
			network := stack + "_lan"
			file := filepath.Join(t.TempDir(), "compose.pkl")
			t.Cleanup(func() {
				runEngineRaw(t, env.engine, "network", "rm", network)
			})
			cleanupStack(t, bin, file, stack)
			subnet := fmt.Sprintf("10.213.%d", n)
			// Never a zero group, which engines would report compressed.
			six := fmt.Sprintf("fd00:d111:%d::", n+1)

			write := func(parentName, gateway, address, image string) {
				t.Helper()
				driverLine, mac := "", `macAddress = "02:00:00:d1:11:01"`
				if driver != "bridge" {
					driverLine = fmt.Sprintf("driver = %q; parent = %q", driver, parentName)
				}
				if driver == "ipvlan" {
					mac = ""
				}
				body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  networks {
    new Network {
      name = "lan"
      %s
      ipv4 { subnet = "%s.0/24"; gateway = "%s"; ipRange = "%s.128/26" }
      ipv6 { subnet = "%s/64"; gateway = "%s1" }
    }
  }
  services {
    ["app"] {
      image = %q
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks { new NetworkAttachment { network = "lan"; ipv4Address = "%s"; ipv6Address = "%s10"; %s } }
    }
    ["auto"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      networks { new NetworkAttachment { network = "lan" } }
    }
  }
}
`, filepath.Join(root, "dill.pkl"), stack, env.engine, driverLine, subnet, gateway, subnet, six, six, image, address, six, mac)
				if err := os.WriteFile(file, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dill := func(args ...string) (string, error) {
				out, err := exec.Command(bin, append([]string{"-f", file, "--timeout", testTimeout()}, args...)...).CombinedOutput()
				return string(out), err
			}
			must := func(args ...string) string {
				t.Helper()
				out, err := dill(args...)
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, out)
				}
				return out
			}
			refused := func(want string, args ...string) {
				t.Helper()
				out, err := dill(args...)
				if err == nil || !strings.Contains(out, want) {
					t.Fatalf("%v: %v; want %q:\n%s", args, err, want, out)
				}
			}
			container := stack + "_app"
			inspect := func(format string) string {
				t.Helper()
				return runEngine(t, env.engine, "inspect", "--format", format, container)
			}
			addresses := func() string {
				t.Helper()
				return inspect(fmt.Sprintf(`{{with index .NetworkSettings.Networks %q}}{{.IPAddress}} {{.GlobalIPv6Address}} {{.MacAddress}}{{end}}`, network))
			}
			gateway, address := subnet+".1", subnet+".10"
			const image = "docker.io/library/busybox:1.36"

			if driver != "bridge" {
				write("dillnone0", gateway, address, image)
				refused("dillnone0", "up")
				if names := stackContainerNames(t, env.engine, stack); names != "" {
					t.Fatalf("containers after a refused parent: %s", names)
				}
			}
			write(parent, gateway, address, image)
			must("up")
			if got := addresses(); !strings.HasPrefix(got+" ", address+" "+six+"10 ") || driver != "ipvlan" && !strings.HasSuffix(strings.ToLower(got), "02:00:00:d1:11:01") {
				t.Fatalf("addresses: %q", got)
			}
			id := inspect("{{.Id}}")
			must("up")
			if after := inspect("{{.Id}}"); after != id {
				t.Fatalf("an unchanged recipe recreated the container:\n%s", must("plan"))
			}
			must("stop")
			must("up")
			if after := inspect("{{.Id}}"); after != id {
				t.Fatal("a stopped container with fixed addresses was recreated")
			}

			write(parent, gateway, subnet+".11", image)
			if out := must("diff"); !strings.Contains(out, "ipv4Address="+subnet+".11") {
				t.Fatalf("plan does not name the address:\n%s", out)
			}
			must("up", "--rollback")
			if got := addresses(); !strings.HasPrefix(got, subnet+".11 ") {
				t.Fatalf("addresses after the change: %q", got)
			}

			write(parent, subnet+".2", subnet+".11", image)
			refused("gateway "+subnet+".1", "plan")
			refused("Dill never recreates", "up")

			// Another stack's subnet is refused while this network has it.
			write(parent, gateway, subnet+".11", image)
			other := filepath.Join(t.TempDir(), "other.pkl")
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(other, []byte(strings.Replace(string(body), stack, stack+"x", 1)), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(bin, "-f", other, "plan").CombinedOutput(); err == nil || !strings.Contains(string(out), "overlaps") {
				t.Fatalf("overlap: %v\n%s", err, out)
			}
			must("down")
		})
	}
}

// A network with subnets is in the result of a host's up, also of one that
// fails after the network was made.
func TestHostApplyRecordsANetworkWithSubnets(t *testing.T) {
	f := newApplyFixture(t)
	network := f.stack + "_lan"
	t.Cleanup(func() { runEngineRaw(t, f.env, "network", "rm", network) })
	f.recipeWith(`networks { new Network { name = "lan"; ipv4 { subnet = "10.213.9.0/24"; gateway = "10.213.9.1" } } }`, map[string]string{
		"web": `image = "` + applyImage + `"; pullPolicy = "missing"; command = List("/no-such-command"); networks { new NetworkAttachment { network = "lan" } }`,
	})
	r := f.request()
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: f.plan(r).Digest}, nil)
	if err == nil || res.Outcome != host.OutcomeFailed {
		t.Fatal("a command that is not there:", err, res)
	}
	runEngine(t, f.env, "network", "inspect", network)
	if got := resultOf(res, host.Network, network); got == nil || got.State != host.ResourceDone {
		t.Fatal(got, res)
	}
}
