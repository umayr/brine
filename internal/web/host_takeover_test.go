package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// madeAgain is a stack on a paired host that Brine never deployed, over the
// volumes and snapshots an earlier one of its name left, a restore of which
// did not finish.
func madeAgain(t *testing.T) *deployRig {
	t.Helper()
	r := rollbackRig(t, "paired")
	r.host.actions = []string{"up", "start", "recover", "job"}
	r.host.pinned, r.host.saves, r.host.restoring = true, true, true
	r.host.images = []*agentapi.PlannedImage{planImage(webImage, "web")}
	r.host.engineImages = []string{"sha256:old", "sha256:new"}
	r.host.saved = []*agentapi.DataSnapshot{{Id: savedID, Service: "web", State: "saved", ImageId: "sha256:old", Kind: "update", RequestId: otherRequest}}
	r.host.dataUnknown = []*agentapi.UnknownData{{Service: "web", SnapshotId: savedID, RequestId: otherRequest}}
	r.host.volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}, {Name: "web_logs", Stack: "web"}}
	return r
}

// madeAgainOn is madeAgain on the target given.
func madeAgainOn(t *testing.T, target string) *deployRig {
	t.Helper()
	r := rollbackRig(t, target)
	paired := madeAgain(t)
	r.host.actions, r.host.pinned, r.host.saves, r.host.restoring = paired.host.actions, true, true, true
	r.host.images, r.host.engineImages, r.host.saved = paired.host.images, paired.host.engineImages, paired.host.saved
	r.host.dataUnknown, r.host.volumes = paired.host.dataUnknown, paired.host.volumes
	return r
}

// Each automated call is refused over the leftover volumes until its caller
// names exactly those, and never where they cannot be read.
func TestTakeOverIsConfirmedByNamingTheVolumes(t *testing.T) {
	calls := map[string]func(*deployRig, context.Context) error{
		"restore": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostRestore(ctx, "web", "api: k", "web", savedID, "web", true, false)
			return err
		},
		"accept": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostAccept(ctx, "web", "api: k", []string{"web"}, "web", true, false)
			return err
		},
		"start fresh": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostAccept(ctx, "web", "api: k", []string{"web"}, "web", true, true)
			return err
		},
		"up": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostDeploy(ctx, "web", "api: k", hostdeploy.ActionUp, "", true, nil)
			return err
		},
		"rollback": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostUp(ctx, "web", "api: k", true, false)
			return err
		},
		"job": func(r *deployRig, ctx context.Context) error {
			_, err := r.handler.AutomateHostJob(ctx, "web", "api: k", "migrate", false)
			return err
		},
		"update": func(r *deployRig, ctx context.Context) error {
			review, err := r.handler.UpdatePull(ctx, "web", "api: k", nil, false, false)
			if err != nil {
				return err
			}
			_, err = r.handler.ApplyUpdate(ctx, "web", "api: k", review.Record.RequestID)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			r := madeAgain(t)
			ctx := context.Background()
			naming := func(v ...string) context.Context { return hostdeploy.WithTakeOverVolumes(ctx, v) }
			for why, c := range map[string]context.Context{
				"unnamed": ctx, "empty": naming(), "one of two": naming("web_data"),
				"another": naming("web_data", "other"), "one more": naming("web_data", "web_logs", "other"),
			} {
				if err := call(r, c); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.applies != 0 {
					t.Fatalf("%s: %v (applies %d)", why, err, r.host.applies)
				}
			}
			r.host.volumesErr = errors.New("unreadable")
			if err := call(r, naming("web_data", "web_logs")); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.applies != 0 {
				t.Fatalf("unreadable: %v", err)
			}
			r.host.volumesErr = nil
			if err := call(r, naming("web_logs", "web_data")); err != nil || r.host.applies != 1 {
				t.Fatalf("named: %v (applies %d)", err, r.host.applies)
			}
		})
	}
}

// The update's apply reads the volumes again: a review made before they changed
// is not sent.
func TestUpdateApplyRechecksTheNamedVolumes(t *testing.T) {
	r := madeAgain(t)
	ctx := hostdeploy.WithTakeOverVolumes(context.Background(), []string{"web_data", "web_logs"})
	review, err := r.handler.UpdatePull(ctx, "web", "api: k", nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	r.host.volumes = append(r.host.volumes, &agentapi.Volume{Name: "web_new", Stack: "web"})
	if _, err := r.handler.ApplyUpdate(ctx, "web", "api: k", review.Record.RequestID); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.applies)
	}
}

// Names sent where nothing is left to take over are refused.
func TestNamingVolumesWithNoTakeOverIsRefused(t *testing.T) {
	r := madeAgain(t)
	r.host.volumes, r.host.dataUnknown = nil, nil
	ctx := hostdeploy.WithTakeOverVolumes(context.Background(), []string{"web_data"})
	_, err := r.handler.AutomateHostDeploy(ctx, "web", "api: k", hostdeploy.ActionUp, "", true, nil)
	if !errors.Is(err, hostdeploy.ErrNoTakeOver) && !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.applies)
	}
}

// Accepting is the first call of a stack made again: Brine knows nothing of its
// data until it asks the host, which sends no deploy.
func TestAcceptDataIsTheFirstCallOfAStackMadeAgain(t *testing.T) {
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			r := madeAgainOn(t, target)
			accept := func(ctx context.Context, mayBeWriting bool) error {
				_, err := r.handler.AutomateHostAccept(ctx, "web", "api: k", []string{"web"}, "web", mayBeWriting, false)
				return err
			}
			ctx := context.Background()
			// Only the host names the restore, so nothing says its command ended.
			if err := accept(ctx, false); !errors.Is(err, ErrMayBeWriting) {
				t.Fatalf("may be writing: %v", err)
			}
			var takeOver *hostdeploy.TakeOverError
			if err := accept(ctx, true); !errors.As(err, &takeOver) || strings.Join(takeOver.Volumes, ",") != "web_data,web_logs" {
				t.Fatalf("unnamed: %v", err)
			}
			if r.host.applies != 0 {
				t.Fatalf("applies %d", r.host.applies)
			}
			if err := accept(hostdeploy.WithTakeOverVolumes(ctx, takeOver.Volumes), true); err != nil || r.host.applies != 1 {
				t.Fatalf("named: %v (applies %d)", err, r.host.applies)
			}
		})
	}
}

// A host that says nothing is unknown leaves accept refused, with nothing sent.
func TestAcceptDataWhereTheHostKnowsNothingUnknown(t *testing.T) {
	r := madeAgain(t)
	r.host.dataUnknown = nil
	_, err := r.handler.AutomateHostAccept(context.Background(), "web", "api: k", []string{"web"}, "web", true, false)
	if !errors.Is(err, hostdeploy.ErrNotUnknown) || r.host.applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.applies)
	}
}

// The review says where a volume Dill did not make came from.
func TestReviewSaysWhereAVolumeCameFrom(t *testing.T) {
	r, _ := updateRig(t, "paired", newImage())
	r.host.answer = nil
	r.host.volumes = []*agentapi.Volume{{Name: "web_pg", ComposeProject: "web"}, {Name: "web_logs"}}
	review := r.post("/web/stacks/web/host/plan", url.Values{}).Body.String()
	for _, want := range []string{"data-host-volumes-other", "from Compose project", "not made by Dill", `name="take_over"`, "Use the existing data in these volumes"} {
		if !strings.Contains(review, want) {
			t.Fatalf("review lacks %q: %s", want, review)
		}
	}
	if strings.Contains(review, "from an earlier stack") {
		t.Fatalf("review calls it an earlier stack's: %s", review)
	}
}
