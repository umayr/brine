//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

const limitsRecipe = `amends "../dill.pkl"
engine = "docker"
services {
  ["web"] { image = "busybox"; restart = "no" }
  ["own"] { image = "busybox"; restart = "no"; memLimit = 32.mib; pidsLimit = 7; logging { driver = "json-file"; maxSize = 1.mib } }
}
`

var limits = host.HostDefaults{MemoryPercent: 50, PidsLimit: 100, LogMaxSize: 10 << 20, LogMaxFile: 3}

// limitsRig is an engine that says how much memory it has and what it can do.
func limitsRig(t *testing.T, info map[string]any) (*upRig, *host.Request) {
	r := newUpRig(t, limitsRecipe, nil)
	said := map[string]any{"MemTotal": 1<<30 + 12345, "MemoryLimit": true, "PidsLimit": true, "LoggingDriver": "json-file", "DockerRootDir": "/data"}
	for k, v := range info {
		said[k] = v
	}
	r.engine.base.set(func() { r.engine.base.info = said })
	request := r.request()
	return r, &request
}

func limitPlan(t *testing.T, r *upRig, request host.Request) host.Plan {
	t.Helper()
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	return plan
}

func limitUp(t *testing.T, r *upRig, request host.Request) {
	t.Helper()
	plan := limitPlan(t, r, request)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := r.h.Apply(ctx, host.ApplyRequest{RequestID: newID(), Request: request, Digest: plan.Digest}, nil); err != nil {
		t.Fatal(err, detailOf(err))
	}
}

func changeOf(t *testing.T, plan host.Plan, service string) host.Change {
	t.Helper()
	i := slices.IndexFunc(plan.Changes, func(c host.Change) bool { return c.Resource.Kind == host.Container && c.Resource.Service == service })
	if i < 0 {
		t.Fatalf("no change of %s: %+v", service, plan.Changes)
	}
	return plan.Changes[i]
}

// A host's defaults reach what sets none, are marked in the plan, and are
// planned back out when switched off. A recipe's own value wins.
func TestHostDefaults(t *testing.T) {
	r, request := limitsRig(t, nil)
	limitUp(t, r, *request) // without defaults, as before them
	request.Defaults = limits

	plan := limitPlan(t, r, *request)
	web := changeOf(t, plan, "web")
	want := []host.Field{{Name: "memLimit", After: "512 MiB"}, {Name: "pidsLimit", After: "100"}, {Name: "logging", After: "10 MiB × 3"}}
	if web.Verb != host.VerbRecreate || !slices.Equal(web.Defaults, want) {
		t.Errorf("web: %+v", web)
	}
	for _, f := range web.Fields {
		if f.HostDefault != slices.ContainsFunc(want, func(w host.Field) bool { return w.Name == f.Name }) {
			t.Errorf("the mark of %+v", f)
		}
	}
	if own := changeOf(t, plan, "own"); own.Verb != host.VerbNone || own.Defaults != nil {
		t.Errorf("a recipe's own limits: %+v", own)
	}
	limitUp(t, r, *request)
	if again := changeOf(t, limitPlan(t, r, *request), "web"); again.Verb != host.VerbNone {
		t.Errorf("the same defaults again: %+v", again)
	}

	request.Defaults = host.HostDefaults{}
	if back := changeOf(t, limitPlan(t, r, *request), "web"); back.Verb != host.VerbRecreate || back.Defaults != nil {
		t.Errorf("switched off: %+v", back)
	}
}

func TestHostDefaultsThatCannotBeUsed(t *testing.T) {
	for why, info := range map[string]map[string]any{
		"The host's memory is not known": {"MemTotal": 0},
		"The engine cannot limit memory": {"MemoryLimit": false},
	} {
		r, request := limitsRig(t, info)
		request.Defaults = limits
		plan := limitPlan(t, r, *request)
		if !slices.ContainsFunc(plan.Checks, func(c host.Check) bool {
			return c.ID == host.CheckHostDefaults && c.Status == host.CheckUnknown && strings.HasPrefix(c.Detail, why)
		}) {
			t.Errorf("%s is not said: %+v", why, plan.Checks)
		}
		if slices.ContainsFunc(changeOf(t, plan, "web").Defaults, func(f host.Field) bool { return f.Name == "memLimit" }) {
			t.Errorf("%s, and a memory limit is set", why)
		}
	}
}

// A request of an action that creates no container takes no defaults and no
// disk limit.
func TestHostLimitsAreRefused(t *testing.T) {
	r, request := limitsRig(t, nil)
	for name, change := range map[string]func(*host.Request){
		"defaults of a stop":    func(q *host.Request) { q.Action, q.Defaults = host.Stop, limits },
		"a disk limit of down":  func(q *host.Request) { q.Action, q.MinFreeDisk = host.Down, 1 },
		"a percentage too high": func(q *host.Request) { q.Defaults.MemoryPercent = 96 },
	} {
		q := *request
		q.Timeout = 0
		change(&q)
		if _, err := r.h.Plan(context.Background(), q); reasonOf(err) != host.ReasonInvalidRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDiskCheck(t *testing.T) {
	r, request := limitsRig(t, nil)
	request.MinFreeDisk = 2 << 30
	free, readable := uint64(1<<30), true
	defer host.SetFreeSpace(func(string) (uint64, bool) { return free, readable })()
	check := func(plan host.Plan) host.CheckStatus {
		for _, c := range plan.Checks {
			if c.ID == host.CheckDiskFree {
				return c.Status
			}
		}
		return ""
	}

	full := limitPlan(t, r, *request)
	if check(full) != host.CheckFail {
		t.Fatalf("a full disk: %+v", full.Checks)
	}
	_, err := r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: *request, Digest: full.Digest}, nil)
	if reasonOf(err) != host.ReasonCheckFailed || !strings.Contains(detailOf(err), "1.0 GiB free") {
		t.Fatalf("an up on a full disk: %v %s", err, detailOf(err))
	}
	readable = false
	if got := check(limitPlan(t, r, *request)); got != host.CheckUnknown {
		t.Errorf("an unreadable disk: %q", got)
	}
	limitUp(t, r, *request) // and goes on
	readable = true
	if got := check(limitPlan(t, r, *request)); got != "" {
		t.Errorf("nothing to create on a full disk: %q", got)
	}
}

func reasonOf(err error) host.Reason {
	var refused *host.Error
	if errors.As(err, &refused) {
		return refused.Reason
	}
	return ""
}
