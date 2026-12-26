//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const stepsRecipe = `amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"; environment { ["VERSION"] = read("env:VERSION"); ["KEY"] = "sentinel-value-1" } }
} }
`

// told is each step as "kind name state cause code".
func told(steps []host.Step) []string {
	var out []string
	for _, s := range steps {
		line := strings.TrimSpace(fmt.Sprintf("%s %s", s.Kind, s.Resource.Name)) + " " + string(s.State)
		if s.Cause != "" {
			line += " " + string(s.Cause)
		}
		if s.ExitCode != nil {
			line += fmt.Sprintf(" %d", *s.ExitCode)
		}
		out = append(out, line)
	}
	return out
}

func wantSteps(t *testing.T, steps []host.Step, want ...string) {
	t.Helper()
	if got := told(steps); !slices.Equal(got, want) {
		t.Fatalf("steps:\n have %q\n want %q", got, want)
	}
	for i, s := range steps {
		if s.Start.IsZero() || (s.State == host.StepRunning) != s.End.IsZero() && s.State != host.StepUnknown || !s.End.IsZero() && s.End.Before(s.Start) ||
			i > 0 && !s.End.IsZero() && s.End.Before(steps[i-1].End) {
			t.Fatalf("times: %+v", steps)
		}
	}
}

// A deploy lists what it did, and while it runs the present step is the last.
func TestStepsOfAGoodDeploy(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, stepsRecipe, nil)
	r.engine.missing = map[string]bool{"busybox": true}
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	id, during := newID(), [][]string{}
	r.engine.arrives = func(method, path string) {
		if strings.HasSuffix(path, "/images/create") || method == "POST" && strings.HasSuffix(path, "/start") {
			now, err := r.h.Status(context.Background(), id)
			if err != nil || now.Outcome != host.OutcomeRunning {
				t.Error(now.Outcome, err)
			}
			during = append(during, told(now.Steps))
		}
	}
	res, err := r.h.Apply(t.Context(), host.ApplyRequest{RequestID: id, Request: r.request(), Digest: plan.Digest}, nil)
	r.engine.arrives = nil
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	wantSteps(t, res.Steps, "pulling busybox done", "checking done", "starting app_web done")
	want := [][]string{{"checking running", "pulling busybox running"}, {"pulling busybox done", "checking done", "starting app_web running"}}
	if fmt.Sprint(during) != fmt.Sprint(want) {
		t.Fatalf("while it ran: %q", during)
	}
	// The same from the record, also after a restart.
	recorded, err := r.h.Status(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	wantSteps(t, recorded.Steps, told(res.Steps)...)

	r.vars["VERSION"] = "2"
	wantSteps(t, r.up().Steps, "checking done", "replacing app_web done")
}

// A container that ends at once is read before it is removed, and the previous
// one is back.
func TestStepsAndOutputOfARollback(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, stepsRecipe, nil)
	old := r.up()
	r.vars["VERSION"], r.rollback = "2", true
	r.engine.logs = "\x1b[31mopening\x1b[0m\r\nkey sentinel-value-1 is wrong\n"
	first := r.container("web").id
	for _, c := range []struct {
		end  upEnd
		want string
	}{{upEnd{3, false}, "exited 3"}, {upEnd{137, true}, "out_of_memory 137"}} {
		r.engine.ends = func(c2 *upContainer) *upEnd {
			if c2.id == first {
				return nil
			}
			return &c.end
		}
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		res, err := r.apply(plan, 0, "")
		if err == nil || res.Outcome != host.OutcomeFailed || r.container("web").id != old.Resources[0].ContainerID && r.container("web").id != first {
			t.Fatal(res.Outcome, err)
		}
		wantSteps(t, res.Steps, "checking done", "replacing app_web done", "waiting app_web failed "+c.want, "returning app_web done")
		out := r.h.FailedOutput(res.RequestID)
		if len(out) != 1 || out[0].Unavailable || out[0].Resource.Service != "web" || !slices.Equal(out[0].Lines, []string{"opening", "key [redacted] is wrong"}) {
			t.Fatalf("output: %+v", out)
		}
		r.notWritten("opening")
	}
	// The stack's next request that changes something lets go of it.
	last := r.h
	r.engine.ends = nil
	next := r.up()
	if out := last.FailedOutput(next.RequestID); out != nil {
		t.Fatalf("output of a good deploy: %+v", out)
	}
	r.engine.mu.Lock()
	defer r.engine.mu.Unlock()
	if len(r.engine.containers) != 1 {
		t.Fatal("containers left behind")
	}
}

// notWritten checks that no file of the state folder has text.
func (r *upRig) notWritten(text string) {
	r.t.Helper()
	err := filepath.WalkDir(r.h.StateDirForTest(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), text) {
			r.t.Errorf("%s holds the output", path)
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// An app prints what is in its secret file. Where that file cannot be read any
// more, the output is left out: its value could not be told from the rest.
func TestOutputNeverShowsASecretFile(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, fmt.Sprintf(`amends "../dill.pkl"
config { name = "app"; engine = "docker"
  secrets { new { name = "token" } }
  services { ["web"] { image = "busybox"; secrets { new { name = "token"; target = "/run/secrets/token"; uid = %d; gid = %d } } } }
}
`, os.Getuid(), os.Getgid()), nil)
	grants, err := r.h.SecretRequirements(t.Context(), "app", *r.request().Recipe)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.engine.logs = "token file-sentinel-2\n"
	for _, gone := range []bool{false, true} {
		if err := r.h.WriteSecret(t.Context(), "app", grants[0], []byte("file-sentinel-2\n")); err != nil {
			t.Fatal(err, detailOf(err))
		}
		r.engine.ends = func(*upContainer) *upEnd {
			if gone {
				if _, err := r.h.RemoveSecretFileForTest("app", "token"); err != nil {
					t.Error(err)
				}
			}
			return &upEnd{code: 1}
		}
		plan, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		res, _ := r.apply(plan, 0, "")
		out := r.h.FailedOutput(res.RequestID)
		if len(out) != 1 || out[0].Unavailable != gone || !gone && strings.Join(out[0].Lines, "") != "token [redacted]" || gone && out[0].Lines != nil {
			t.Fatalf("gone %v: %+v %v", gone, out, told(res.Steps))
		}
	}
}

// A pull that fails is the last step, and nothing was changed.
func TestStepsOfAFailedPull(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, stepsRecipe, nil)
	r.engine.missing = map[string]bool{"busybox": true}
	r.engine.refuse = func(_, path string) bool { return strings.HasSuffix(path, "/images/create") }
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	res, err := r.apply(plan, 0, "")
	if err == nil || res.Outcome != host.OutcomeDeclined {
		t.Fatal(res.Outcome, err)
	}
	got := told(res.Steps)
	if !slices.Equal(got, []string{"checking done", "pulling busybox failed image_unavailable"}) {
		t.Fatalf("%q", got)
	}
}

// An engine that never answers a create leaves a step whose end is not known.
func TestStepOfALostCreateIsUnknown(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, stepsRecipe, nil)
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	r.engine.arm(0, "")
	calls := 0
	r.engine.arrives = func(method, path string) {
		r.engine.mu.Lock()
		defer r.engine.mu.Unlock()
		if method == "POST" && strings.HasSuffix(path, "/start") && calls == 0 {
			calls++
			r.engine.at, r.engine.fault = r.engine.calls+1, faultLost
		}
	}
	res, err := r.h.Apply(t.Context(), host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest}, nil)
	if err == nil || res.Outcome != host.OutcomeUnknown {
		t.Fatal(res.Outcome, err)
	}
	if got := told(res.Steps); !strings.HasPrefix(got[len(got)-1], "starting app_web unknown") {
		t.Fatalf("%q", got)
	}
}

// A record written before there were steps still reads, and one that a killed
// process left in a step says that its end is not known.
func TestStepsOfOtherRecords(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, stepsRecipe, nil)
	res := r.up()
	path := filepath.Join(r.h.StateDirForTest(), "request-"+res.RequestID+".json")
	rewrite := func(change func(map[string]any)) host.Result {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		change(record)
		if data, err = json.Marshal(record); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := r.h.Status(t.Context(), res.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	cut := rewrite(func(record map[string]any) {
		steps := record["steps"].([]any)
		last := steps[len(steps)-1].(map[string]any)
		last["state"] = "running"
		delete(last, "end")
	})
	wantSteps(t, cut.Steps, "checking done", "starting app_web unknown")
	if old := rewrite(func(record map[string]any) { delete(record, "steps") }); old.Steps != nil || old.Outcome != host.OutcomeSucceeded || len(old.Resources) == 0 {
		t.Fatalf("%+v", old)
	}
}

// Only the end of long output is kept, and never a line that lost its start.
func TestPlainLines(t *testing.T) {
	t.Parallel()
	if got := host.PlainLines([]byte("one\r\n\x1b[2Ktwo\x07\n\n"), 100); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("%q", got)
	}
	if got := host.PlainLines([]byte("abcdef\nxyz\n"), 6); !slices.Equal(got, []string{"…ef", "xyz"}) {
		t.Fatalf("%q", got)
	}
	if got := host.PlainLines(nil, 6); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}
