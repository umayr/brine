//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A job with a service's settings joins declared networks and has its limits,
// hosts, device, init and logging, also before any deployment.
func TestJobSettings(t *testing.T) {
	s := newJobStack(t, "dill-jobsettings")
	engine := engineBinaryName(s.engine)
	shared, web, own := s.stack+"-shared", s.stack+"-web", s.stack+"_own"
	const image = "docker.io/library/alpine:3.22"
	// Podman 4 cannot join two networks, so the job joins one there.
	two := joinsTwoNetworks(t, s.engine)
	ownNetwork, joinsOwn := `["own"] {}`, `; ["own"] {}`
	if !two {
		ownNetwork, joinsOwn = "", ""
	}
	// The job sees its own limits, or fails.
	script := `set -e
test "$(wget -qO- http://web)" = ok
grep host.docker.internal /etc/hosts
test "$(cat /sys/fs/cgroup/memory.max)" = 268435456
test "$(cat /sys/fs/cgroup/pids.max)" = 100
test "$(cut -d' ' -f1,2 /sys/fs/cgroup/cpu.max)" = '100000 100000'
test "$(cat /proc/1/comm)" != sh
test -c /dev/audit`
	body := fmt.Sprintf(`amends %q
name = %q
engine = %q
networks {
  ["shared"] { ownership = "external"; engineName = %q }
  %s
}
jobs {
  ["audit"] {
    image = %q
    command { "sh"; "-c"; #"""
%s
"""# }
    trigger = "manual"
    networks { ["shared"] {}%s }
    extraHosts { new { hostname = "host.docker.internal"; address = "host-gateway" } }
    memLimit = 256.mib
    cpus = 1
    pidsLimit = 100
    devices { new { hostPath = "/dev/null"; containerPath = "/dev/audit" } }
    init = true
    logging { driver = "json-file"; maxSize = 10.mib }
  }
}
services {
  ["app"] { image = %q; command { "sleep"; "300" }; stopGracePeriod = 1.s }
}
`, s.schema, s.stack, s.engine, shared, ownNetwork, image, script, joinsOwn, image)
	if err := os.WriteFile(s.cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// Registered first, so these run once the stack is gone.
	t.Cleanup(func() {
		_ = exec.Command(engine, "rm", "-f", web).Run()
		_ = exec.Command(engine, "network", "rm", shared).Run()
		_ = exec.Command(engine, "network", "rm", own).Run()
		_ = exec.Command(engine, "network", "rm", s.stack).Run()
	})
	t.Cleanup(func() { _ = exec.Command(s.bin, s.args("teardown", "--yes")...).Run() })
	runEngine(t, s.engine, "pull", image)
	runEngine(t, s.engine, "pull", "docker.io/library/busybox:1.36")

	jobs := func() string {
		return runEngine(t, s.engine, "ps", "-a", "--filter", "label=dill.job-stack="+s.stack, "--format", "{{.Names}}")
	}
	exists := func(network string) bool {
		_, err := runEngineRaw(t, s.engine, "network", "inspect", network)
		return err == nil
	}
	out, err := exec.Command(s.bin, s.args("job", "audit")...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "external network") {
		t.Fatalf("missing external network: err=%v output=%s", err, out)
	}
	if got := jobs(); got != "" || exists(own) {
		t.Fatalf("changed despite the missing network: %s", got)
	}

	runEngine(t, s.engine, "network", "create", shared)
	runEngine(t, s.engine, "run", "-d", "--name", web, "--network", shared, "--network-alias", "web",
		"docker.io/library/busybox:1.36", "sh", "-c", "mkdir /w && echo ok >/w/index.html && exec httpd -f -h /w")
	runDill(t, true, s.bin, s.args("job", "audit")...)
	if exists(own) != two {
		t.Fatal("the job's own network:", exists(own))
	}
	if exists(s.stack) {
		t.Fatal("made the stack's network, which the job does not join")
	}
	logs := runEngine(t, s.engine, "inspect", "--format", "{{.HostConfig.LogConfig}}", strings.TrimSpace(jobs()))
	if !strings.Contains(logs, "10485760") && !strings.Contains(logs, "10.49MB") && !strings.Contains(logs, "10MB") {
		t.Fatal("log settings:", logs)
	}

	// The plan refuses nothing and changes nothing for the job once deployed.
	runDill(t, true, s.bin, s.args("up")...)
	if plan := runDill(t, true, s.bin, s.args("diff", "--format", "json")...); strings.Contains(plan, `"kind": "recreate"`) || strings.Contains(plan, `"kind": "create"`) {
		t.Fatal("changes after up:", plan)
	}
	runDill(t, true, s.bin, s.args("teardown", "--yes")...)
	if got := jobs(); got != "" || exists(own) || !exists(shared) {
		t.Fatalf("after teardown: jobs %q, own network %v, shared %v", got, exists(own), exists(shared))
	}
}

// A hook's job and a check join networks only they use, which the plan lists,
// a second plan finds nothing to do for and teardown removes. The check has the
// settings too: it fails, and with it the deployment, without them.
func TestJobOwnNetworkInDeployment(t *testing.T) {
	s := newJobStack(t, "dill-jobnet")
	own, checked := s.stack+"_own", s.stack+"_checked"
	const image = "docker.io/library/busybox:1.36"
	body := fmt.Sprintf(`amends %q
name = %q
engine = %q
networks { ["own"] {}; ["checked"] {} }
jobs {
  ["seed"] {
    image = %q
    command { "true" }
    networks { ["own"] {} }
    init = true
    memLimit = 64.mib
  }
  ["verify"] {
    image = %q
    command { "sh"; "-c"; #"grep checked.test /etc/hosts && test "$(cat /sys/fs/cgroup/memory.max)" = 67108864"# }
    networks { ["checked"] {} }
    extraHosts { new { hostname = "checked.test"; address = "10.0.0.1" } }
    memLimit = 64.mib
  }
}
services {
  ["app"] {
    image = %q
    restart = "no"
    stopGracePeriod = 1.s
    command { "sleep"; "300" }
    hooks = new { beforeUp { ["seed"] {} }; check { "verify" } }
  }
}
`, s.schema, s.stack, s.engine, image, image, image)
	if err := os.WriteFile(s.cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := engineBinaryName(s.engine)
	t.Cleanup(func() {
		_ = exec.Command(engine, "network", "rm", own).Run()
		_ = exec.Command(engine, "network", "rm", checked).Run()
		_ = exec.Command(engine, "network", "rm", s.stack).Run()
	})
	t.Cleanup(func() { _ = exec.Command(s.bin, s.args("teardown", "--yes")...).Run() })
	if plan := runDill(t, true, s.bin, s.args("diff", "--format", "json")...); !strings.Contains(plan, own) || !strings.Contains(plan, checked) {
		t.Fatal("the jobs' networks are not planned:", plan)
	}
	runDill(t, true, s.bin, s.args("up")...)
	if plan := runDill(t, true, s.bin, s.args("diff", "--format", "json")...); strings.Contains(plan, `"kind": "recreate"`) || strings.Contains(plan, "create managed") {
		t.Fatal("changes after up:", plan)
	}
	runDill(t, true, s.bin, s.args("teardown", "--yes")...)
	for _, network := range []string{own, checked} {
		if _, err := runEngineRaw(t, s.engine, "network", "inspect", network); err == nil {
			t.Fatal("teardown left", network)
		}
	}
}
