//go:build integration

package server

// The alert of a broken app against a real engine, with Brine's own sampler and
// a clock that runs ahead. It makes and removes its own containers:
//
//	BRINE_TEST_APP_ALERT=docker DOCKER_HOST=... go test -tags "$BUILD_TAGS,integration" -run RealBrokenApp ./internal/server

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

func TestRealBrokenApp(t *testing.T) {
	t.Parallel()
	cli := os.Getenv("BRINE_TEST_APP_ALERT")
	if cli == "" {
		t.Skip("set BRINE_TEST_APP_ALERT to docker or podman, on a disposable engine")
	}
	real, err := engine.NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) *exec.Cmd {
		if cli == "podman" {
			// By the socket Brine reads: these tests have a home of their own, where
			// podman alone would keep other containers.
			args = append([]string{"--url", os.Getenv("DOCKER_HOST")}, args...)
		}
		return exec.Command(cli, args...)
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := command(args...).CombinedOutput(); err != nil {
			t.Fatal(args, err, string(out))
		}
	}
	name := func(service string) string { return "brine-appalert-" + service }
	start := func(service, script string, options ...string) {
		t.Helper()
		t.Cleanup(func() { _ = command("rm", "-f", name(service)).Run() })
		args := append([]string{"run", "-d", "--name", name(service), "--label", "dill.managed=true", "--label", "dill.stack=example", "--label", "dill.service=" + service}, options...)
		run(append(args, "docker.io/library/busybox:latest", "sh", "-c", script)...)
	}
	const serve = "trap 'exit 0' TERM; while :; do sleep 1; done"

	s, _, runner, _ := dispatcherServerOn(t, cli)
	s.Agent = agent.NewLocalAgent(real, runner)
	ahead := time.Duration(0)
	key, err := webhooks.LoadKey(s.Config.WebhooksDir() + "/" + webhooks.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, s.webhooks.Close())
	s.webhooks, err = webhooks.OpenExisting(webhooks.Config{Directory: s.Config.WebhooksDir(), EncryptionKey: key, MaxPending: s.Config.WebhooksMaxPending, Retention: s.Config.WebhooksRetention,
		Now: func() time.Time { return time.Now().UTC().Add(ahead) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	endpoint, _, err := s.webhooks.SaveEndpoint(ctx, webhooks.Endpoint{Name: "apps", URL: "https://hooks.example.test/apps", Enabled: true, Events: []string{"stack.broken", "stack.recovered"}})
	if err != nil {
		t.Fatal(err)
	}
	seen, missed := map[string]bool{}, 0
	// watch samples for d of Brine's time, half a minute each real second, and
	// returns what was published meanwhile.
	watch := func(d time.Duration) []string {
		t.Helper()
		for end := ahead + d; ahead < end; ahead += 30 * time.Second {
			// A busy engine can miss a read, as the sampler may.
			started := time.Now()
			if err := s.sampleLocalRuntime(ctx); err != nil {
				_, listErr := real.ListContainers(ctx)
				t.Log("sample missed after", time.Since(started), err, listErr)
				missed++
			}
			time.Sleep(time.Second)
		}
		deliveries, err := s.webhooks.Deliveries(ctx, endpoint.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range deliveries {
			if !seen[d.Event.ID] {
				seen[d.Event.ID] = true
				said := d.Event.Type + " " + strings.Join(d.Event.Services, ",")
				if len(d.Event.ServiceWords) > 0 {
					said += " " + strings.Join(d.Event.ServiceWords, ",")
				}
				out = append(out, said)
			}
		}
		slices.Sort(out)
		return out
	}

	start("steady", serve)
	start("person", serve, "--restart", "unless-stopped")
	start("asked", "trap 'exit 143' TERM; while :; do sleep 1; done", "--restart", "always")
	start("stubborn", "trap '' TERM; while :; do sleep 1; done", "--restart", "unless-stopped")
	start("sick", serve, "--health-cmd", "test ! -f /tmp/sick", "--health-interval", "1s", "--health-retries", "1")
	if got := watch(3 * time.Minute); len(got) != 0 {
		t.Fatal("nothing is wrong:", got)
	}

	// One a person stops is not broken.
	run("stop", name("person"))
	run("stop", name("asked"))
	run("stop", "-t", "1", name("stubborn")) // ends with 137
	if got := watch(5 * time.Minute); len(got) != 0 {
		t.Fatal("stopped by a person:", got)
	}

	start("loop", "exit 1", "--restart", "always")
	run("exec", name("sick"), "touch", "/tmp/sick")
	time.Sleep(20 * time.Second)
	got := watch(4 * time.Minute)
	t.Log("broken:", got)
	// One that restarts slower may be told of a sample later.
	if len(got) == 0 || !strings.Contains(strings.Join(got, " "), "loop") || !strings.Contains(strings.Join(got, " "), "sick") || !strings.Contains(strings.Join(got, " "), "unhealthy") || strings.Contains(strings.Join(got, " "), "stack.recovered") {
		t.Fatal("broken:", got)
	}
	if got := watch(10 * time.Minute); len(got) != 0 {
		t.Fatal("told again:", got)
	}

	run("exec", name("sick"), "rm", "/tmp/sick")
	run("rm", "-f", name("loop"))
	start("loop", serve, "--restart", "always")
	// The new one is restarting to Brine until it has restarted never, and
	// healthy once checked.
	time.Sleep(10 * time.Second)
	got = watch(8 * time.Minute)
	t.Log("recovered:", got)
	if !slices.Equal(got, []string{"stack.recovered loop,sick"}) {
		t.Fatal("recovered:", got)
	}
	if missed > 3 {
		t.Fatal("samples missed:", missed)
	}
}
