//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// saidSteps are steps as "kind service state cause exit code".
func saidSteps(steps []host.Step) []string {
	var out []string
	for _, s := range steps {
		line := string(s.Kind)
		for _, part := range []string{s.Resource.Service, string(s.State), string(s.Cause)} {
			if part != "" {
				line += " " + part
			}
		}
		if s.ExitCode != nil {
			line += fmt.Sprintf(" %d", *s.ExitCode)
		}
		out = append(out, line)
	}
	return out
}

// noticedOOM reports whether the engine had said, when the web container ended
// with 137, that it ran out of memory.
func noticedOOM(t *testing.T, f *applyFixture, since time.Time) bool {
	t.Helper()
	at := func(when time.Time) string { return fmt.Sprintf("%d.%09d", when.Unix(), when.Nanosecond()) }
	events := runEngine(t, f.env, "events", "--since", at(since), "--until", at(time.Now()),
		"--filter", "event=oom", "--filter", "event=die",
		"--format", "{{.Action}} {{.Actor.Attributes.name}} {{.Actor.Attributes.exitCode}}")
	noticed := false
	for line := range strings.Lines(events) {
		said := strings.Fields(line)
		if len(said) < 3 || said[1] != f.stack+"_web" {
			continue
		}
		if said[0] == "oom" {
			noticed = true
		} else if said[2] == "137" {
			return noticed
		}
	}
	return false
}

// The steps of a request are what an engine did, the same afterwards as in the
// record, and the last output of a container that failed is there after the
// roll-back removed it, without the recipe's values.
func TestHostApplySteps(t *testing.T) {
	f, proxy := proxied(t)
	const secret = "planted-step-value"
	runs := func(command, extra string) string {
		return `image = "` + applyImage + `"; pullPolicy = "missing"; restart = "no"; command { "sh"; "-c"; "` + command + `" }; environment { ["K"] = read("env:VALUE") } ` + extra
	}
	const stays = "echo boot $K; trap 'exit 0' TERM; while true; do sleep 1; done"
	health := func(argv string) string {
		return `healthcheck { test { "` + argv + `" }; interval = 1.s; timeout = 5.s; startPeriod = null; retries = 2 }`
	}
	up := func(web string) host.Result {
		t.Helper()
		f.recipe(map[string]string{"web": web})
		r := f.request()
		r.Recipe.Variables = map[string]string{"VALUE": secret}
		r.Rollback = true
		res, err := f.apply(r, f.plan(r))
		if (err == nil) != (res.Outcome == host.OutcomeSucceeded) {
			t.Fatal(res.Outcome, err)
		}
		recorded, err := f.h.Status(f.ctx, res.RequestID)
		if err != nil || !slices.Equal(saidSteps(recorded.Steps), saidSteps(res.Steps)) {
			t.Fatalf("recorded %q, told %q: %v", saidSteps(recorded.Steps), saidSteps(res.Steps), err)
		}
		return res
	}
	check := func(what string, res host.Result, outcome host.Outcome, output string, want ...string) {
		t.Helper()
		if got := saidSteps(res.Steps); res.Outcome != outcome || !slices.Equal(got, want) {
			t.Errorf("%s: %s\n have %q\n want %q", what, res.Outcome, got, want)
		}
		var lines []string
		for _, o := range f.h.FailedOutput(res.RequestID) {
			if o.Unavailable {
				t.Errorf("%s: no output of %s", what, o.Resource.Name)
			}
			lines = append(lines, o.Lines...)
		}
		if got := strings.Join(lines, "|"); got != output {
			t.Errorf("%s: output %q, want %q", what, got, output)
		}
	}

	check("first", up(runs(stays, health("true"))), host.OutcomeSucceeded, "",
		"checking done", "starting web done", "health web done")
	before := f.names()

	check("unhealthy", up(runs(stays, health("false"))), host.OutcomeFailed, "boot [redacted]",
		"checking done", "replacing web done", "health web failed unhealthy", "returning web done")

	// Its health check is still to pass when it ends: without one it could be seen
	// running first, which is all that it would be waited for.
	unsettled := strings.Replace(health("false"), "retries = 2", "retries = 60", 1)
	check("exits", up(runs("echo dying of $K; exit 3", unsettled)), host.OutcomeFailed, "dying of [redacted]",
		"checking done", "replacing web done", "health web failed exited 3", "returning web done")

	since := time.Now()
	killed, why := up(runs("echo dying; exec tail /dev/zero", "memLimit = 16.mib; "+unsettled)), "out_of_memory 137"
	// Neither engine always notices what killed a container, on a busy machine
	// above all. Dill can then only say how it ended. Docker says when it did.
	if (f.env == "podman" || !noticedOOM(t, f, since)) && slices.Contains(saidSteps(killed.Steps), "health web failed exited 137") {
		why = "exited 137"
	}
	check("out of memory", killed, host.OutcomeFailed, "dying",
		"checking done", "replacing web done", "health web failed "+why, "returning web done")

	check("no image", up(strings.Replace(runs(stays, ""), applyImage, "127.0.0.1:1/none:1", 1)), host.OutcomeDeclined, "",
		"checking done", "pulling failed image_unavailable")
	if f.names() != before {
		t.Fatalf("containers changed: %s, were %s", f.names(), before)
	}

	// The engine did it, but its answer was lost: the step does not say either way.
	cut := proxy.add(func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rename") && !strings.Contains(r.URL.Query().Get("name"), "previous")
	}, true, 0)
	cut.armed.Store(true)
	lost := up(runs("exit 5", unsettled))
	cut.armed.Store(false)
	check("lost", lost, host.OutcomeUnknown, "",
		"checking done", "replacing web done", "health web failed exited 5", "returning web unknown engine_unavailable")
}
