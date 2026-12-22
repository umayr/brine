package web

import (
	"context"
	"errors"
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
			// As a caller does, an up is tried first: its plan says whose data is
			// unknown, which an accept needs.
			if err := calls["up"](r, ctx); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) {
				t.Fatalf("first up: %v", err)
			}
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
