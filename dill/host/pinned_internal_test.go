package host

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/plan"
)

var oneID, twoID = strings.Repeat("1", 64), strings.Repeat("2", 64)

func pinnedEvaluation(r Request) *evaluated {
	return &evaluated{request: r, cfg: &config.DillConfig{
		Services: map[string]*config.Service{
			"web": {Image: "app", DependsOn: []string{"db"}},
			"db":  {Image: "app"},
		},
		Jobs: map[string]*config.Job{
			"first":  {Image: "app", Command: []string{"true"}},
			"second": {Image: "app", Command: []string{"true"}, AfterJobs: []string{"first"}},
		},
	}}
}

func TestPin(t *testing.T) {
	t.Parallel()
	h := &Host{kind: Docker}
	request := Request{Action: Up, Images: map[string]string{"web": oneID, "db": "sha256:" + twoID}, JobImages: map[string]string{"first": oneID}}
	ev := pinnedEvaluation(request)
	if err := h.pin(ev); err != nil {
		t.Fatal(err)
	}
	// Two services of one reference run different images.
	if ev.cfg.Services["web"].ImageRef() != "sha256:"+oneID || ev.cfg.Services["db"].ImageRef() != "sha256:"+twoID ||
		ev.cfg.Jobs["first"].Workload().ImageRef() != "sha256:"+oneID || ev.cfg.Services["web"].Image != "app" {
		t.Fatal(ev.cfg.Services["web"].ImageRef(), ev.cfg.Services["db"].ImageRef())
	}
	pinnedHash, err := config.ServiceConfigHash("s", "db", ev.cfg.Services["db"])
	if err != nil {
		t.Fatal(err)
	}
	plain, err := config.ServiceConfigHash("s", "db", &config.Service{Image: "app"})
	if err != nil || plain != pinnedHash {
		t.Fatal("the pin changed the config hash", err)
	}
	for name, test := range map[string]struct {
		change func(*Request)
		names  string
	}{
		"a service without one": {func(r *Request) { delete(r.Images, "db") }, "db"},
		"a dependency of one":   {func(r *Request) { r.Services = []string{"web"}; delete(r.Images, "db") }, "db"},
		"an unknown service":    {func(r *Request) { r.Images["gone"] = oneID }, "gone"},
		"an unknown job":        {func(r *Request) { r.JobImages = map[string]string{"gone": oneID} }, "gone"},
		"a short ID":            {func(r *Request) { r.Images["web"] = "sha256:abc" }, "web"},
		"a reference for an ID": {func(r *Request) { r.Images["web"] = "app:latest" }, "web"},
	} {
		r := Request{Action: Up, Images: map[string]string{"web": oneID, "db": twoID}}
		test.change(&r)
		var failure *Error
		if err := h.pin(pinnedEvaluation(r)); !errors.As(err, &failure) || failure.Reason != ReasonInvalidRequest || !strings.Contains(failure.Detail, test.names) {
			t.Error(name, err)
		}
	}
}

func TestCheckPins(t *testing.T) {
	t.Parallel()
	images := map[string]string{"web": oneID}
	for name, test := range map[string]struct {
		request Request
		ok      bool
	}{
		"none":           {Request{Action: Down}, true},
		"up":             {Request{Action: Up, Images: images}, true},
		"never":          {Request{Action: Up, Images: images, Pull: PullNever}, true},
		"always":         {Request{Action: Up, Images: images, Pull: PullAlways}, false},
		"another action": {Request{Action: Start, Images: images}, false},
		"jobs alone":     {Request{Action: Up, JobImages: images}, false},
	} {
		if err := checkPins(test.request); (err == nil) != test.ok {
			t.Error(name, err)
		}
	}
}

type presentImages struct {
	enginetest.Empty
	ids map[string]bool
}

func (e presentImages) LocalImageID(_ context.Context, image string, _ string) (string, error) {
	if e.ids[image] {
		return image, nil
	}
	return "", nil
}

func TestCheckPinned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := &Host{kind: Podman}
	hooks := &plan.Plan{Hooks: []plan.HookStep{{Job: "second"}}}
	ev := func(jobs map[string]string) *evaluated {
		ev := pinnedEvaluation(Request{Action: Up, Images: map[string]string{"web": oneID, "db": twoID}, JobImages: jobs})
		if err := h.pin(ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	var failure *Error
	// A hook job and the one it runs after both need an entry.
	err := checkPinned(ctx, presentImages{}, ev(nil), hooks)
	if !errors.As(err, &failure) || failure.Reason != ReasonInvalidRequest || !strings.HasSuffix(failure.Detail, "first, second") {
		t.Fatal(err, failure.Detail)
	}
	// Everything that is missing is named at once.
	gone := strings.Repeat("3", 64)
	err = checkPinned(ctx, presentImages{ids: map[string]bool{oneID: true}}, ev(map[string]string{"first": oneID, "second": gone}), hooks)
	if !errors.As(err, &failure) || failure.Reason != ReasonImageUnavailable || !strings.Contains(failure.Detail, "service db") ||
		!strings.Contains(failure.Detail, "job second") || strings.Contains(failure.Detail, "service web") || strings.Contains(failure.Detail, " for ") {
		t.Fatal(err, failure.Detail)
	}
	if err := checkPinned(ctx, presentImages{ids: map[string]bool{oneID: true, twoID: true}}, ev(map[string]string{"first": oneID, "second": oneID}), hooks); err != nil {
		t.Fatal(err)
	}
}

// keeperEngine keeps tags in memory.
type keeperEngine struct {
	enginetest.Empty
	states  map[string]orchestrator.RunState // by container ID
	tags    []orchestrator.TaggedImage
	gone    map[string]bool // image IDs that are not on the engine
	removed []string
}

func (e *keeperEngine) RunState(_ context.Context, id string) (orchestrator.RunState, error) {
	return e.states[id], nil
}
func (e *keeperEngine) LocalImageID(_ context.Context, image string, _ string) (string, error) {
	if e.gone[image] {
		return "", nil
	}
	return image, nil
}
func (e *keeperEngine) TagImage(_ context.Context, id, repository, tag string) error {
	e.tags = append(e.tags, orchestrator.TaggedImage{Ref: repository + ":" + tag, ID: id})
	return nil
}
func (e *keeperEngine) TaggedImages(context.Context) ([]orchestrator.TaggedImage, error) {
	return slices.Clone(e.tags), nil
}
func (e *keeperEngine) RemoveImage(_ context.Context, ref string, force bool) error {
	if force {
		return errors.New("forced")
	}
	e.removed = append(e.removed, ref)
	e.tags = slices.DeleteFunc(e.tags, func(t orchestrator.TaggedImage) bool { return t.Ref == ref })
	return nil
}

func keepRun(engine *keeperEngine, services ...string) *applyRun {
	a := &applyRun{h: &Host{keepImages: 1}, stack: "app", engine: engine, out: newEmitter("id", nil), timeout: time.Minute,
		ev: &evaluated{cfg: &config.DillConfig{Services: map[string]*config.Service{}}}, final: &core.Plan{},
		byKey: map[string]*item{}, resolved: map[string]string{imageKey("app", ""): twoID}}
	for _, name := range services {
		a.ev.cfg.Services[name] = &config.Service{Image: "app"}
		a.final.Changes = append(a.final.Changes, plan.Change{Service: name, Kind: plan.KindRecreate})
		a.live = append(a.live, liveState{Name: name, Live: &orchestrator.LiveConfig{ID: name, ImageID: oneID}})
	}
	return a
}

// Only an image that was working is kept, a failed Apply keeps everything, a
// rollback drops what it made and success trims to the limit.
func TestKeptTags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	states := map[string]orchestrator.RunState{
		"well":       {Running: true, Health: "healthy"},
		"sick":       {Running: true, Health: "unhealthy"},
		"looping":    {Running: true, Restarting: true},
		"stopped":    {ExitCode: 1},
		"unrecorded": {Running: true},
	}
	old := orchestrator.TaggedImage{Ref: orchestrator.KeptRepository("app", "well") + ":" + orchestrator.KeptTag(time.UnixMilli(1), strings.Repeat("3", 64)), ID: strings.Repeat("3", 64)}
	run := func() (*applyRun, *keeperEngine) {
		engine := &keeperEngine{states: states, tags: []orchestrator.TaggedImage{old}}
		a := keepRun(engine, "well", "sick", "looping", "stopped", "unrecorded")
		a.live[4].Live.ImageID = strings.Repeat("4", 64)
		engine.gone = map[string]bool{strings.Repeat("4", 64): true}
		a.byKey[key(Container, "unrecorded")] = &item{}
		if err := a.keepReplaced(ctx); err != nil {
			t.Fatal(err)
		}
		if len(a.kept) != 1 || a.kept[0].service != "well" || len(engine.tags) != 2 || a.kept[0].it.res.Verb != VerbKeep || a.kept[0].it.res.State != ResourceKept {
			t.Fatal(a.kept, engine.tags)
		}
		if a.byKey[key(Container, "unrecorded")].res.Detail == "" {
			t.Error("an image that is gone is not said")
		}
		return a, engine
	}

	// A failure without a rollback removes nothing.
	a, engine := run()
	a.tidy(ctx, engine, errors.New("failed"))
	if len(engine.removed) != 0 {
		t.Fatal(engine.removed)
	}
	// A rollback removes what was made for the restored service, and no more.
	a, engine = run()
	a.tidy(ctx, engine, &core.RolledBackError{Services: []string{"well"}, Err: errors.New("failed")})
	if !slices.Equal(engine.removed, []string{a.kept[0].ref}) || a.kept[0].it.res.State != ResourceDone || a.kept[0].it.res.Verb != VerbRemove {
		t.Fatal(engine.removed, a.kept[0].it.res)
	}
	// Success trims to one for the service: the older one goes.
	a, engine = run()
	a.tidy(ctx, engine, nil)
	if !slices.Equal(engine.removed, []string{old.Ref}) || len(engine.tags) != 1 {
		t.Fatal(engine.removed, engine.tags)
	}
	// A pruned service loses all of its tags.
	engine = &keeperEngine{tags: []orchestrator.TaggedImage{old}}
	a = keepRun(engine)
	a.final.Changes = []plan.Change{{Service: "app_well", Kind: plan.KindRemove}}
	a.live = []liveState{{Name: "app_well", Live: &orchestrator.LiveConfig{ID: "x", SystemLabels: map[string]string{"dill.service": "well"}}}}
	a.tidy(ctx, engine, nil)
	if !slices.Equal(engine.removed, []string{old.Ref}) {
		t.Fatal(engine.removed)
	}
}

// The recorded images are part of the request, which the digest covers, and a
// request without them reads as it did.
func TestPinsInTheRequest(t *testing.T) {
	t.Parallel()
	plain, err := json.Marshal(Request{Action: Up})
	if err != nil || strings.Contains(string(plain), "Images") {
		t.Fatal(string(plain), err)
	}
	with, err := json.Marshal(Request{Action: Up, Images: map[string]string{"web": oneID}})
	if err != nil || !strings.Contains(string(with), oneID) {
		t.Fatal(string(with), err)
	}
}
