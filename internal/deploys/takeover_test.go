package deploys

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/testutil"
)

// madeAgain is a stack on the host given that Brine never deployed, over the
// volumes and snapshots an earlier one of its name left, a restore of which
// did not finish.
func madeAgain(t *testing.T, host string) *rig {
	t.Helper()
	r := newRig(t)
	testutil.OK(t, r.stacks.SetHost("web", host))
	r.host.Images = []*agentapi.PlannedImage{hosttest.PlannedImage(hosttest.WebImage, "web")}
	r.host.EngineImages = []string{"sha256:old", "sha256:new"}
	r.host.Saved = []*agentapi.DataSnapshot{{Id: "snap-before", Service: "web", State: "saved", ImageId: "sha256:old", Kind: "update", RequestId: strings.Repeat("9", 32)}}
	r.host.DataUnknown = []*agentapi.UnknownData{{Service: "web", SnapshotId: "snap-before", RequestId: strings.Repeat("9", 32)}}
	r.host.Volumes = []*agentapi.Volume{{Name: "web_data", Stack: "web"}, {Name: "web_logs", Stack: "web"}}
	return r
}

// Each automated call is refused over the leftover volumes until its caller
// names exactly those, and never where they cannot be read.
func TestTakeOverIsConfirmedByNamingTheVolumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	calls := map[string]func(*rig, ...string) error{
		"restore": func(r *rig, v ...string) error {
			_, err := r.Restore(ctx, "web", "api: k", "web", "snap-before", "web", true, false, v...)
			return err
		},
		"accept": func(r *rig, v ...string) error {
			_, err := r.Accept(ctx, "web", "api: k", []string{"web"}, "web", true, false, v...)
			return err
		},
		"start fresh": func(r *rig, v ...string) error {
			_, err := r.Accept(ctx, "web", "api: k", []string{"web"}, "web", true, true, v...)
			return err
		},
		"up": func(r *rig, v ...string) error {
			_, err := r.Up(ctx, "web", "api: k", false, false, v...)
			return err
		},
		"rollback": func(r *rig, v ...string) error {
			_, err := r.Up(ctx, "web", "api: k", true, false, v...)
			return err
		},
		"job": func(r *rig, v ...string) error {
			_, err := r.Job(ctx, "web", "api: k", "migrate", false, v...)
			return err
		},
		"update": func(r *rig, v ...string) error {
			review, err := r.UpdatePull(ctx, "web", "api: k", nil, false, false, v...)
			if err != nil {
				return err
			}
			_, err = r.ApplyUpdate(ctx, "web", "api: k", review.Record.RequestID, v...)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			r := madeAgain(t, "h1")
			for why, named := range map[string][]string{
				"unnamed": nil, "empty": {}, "one of two": {"web_data"},
				"another": {"web_data", "other"}, "one more": {"web_data", "web_logs", "other"},
			} {
				if err := call(r, named...); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.Applies != 0 {
					t.Fatalf("%s: %v (applies %d)", why, err, r.host.Applies)
				}
			}
			r.host.VolumesErr = errors.New("unreadable")
			if err := call(r, "web_data", "web_logs"); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.Applies != 0 {
				t.Fatalf("unreadable: %v", err)
			}
			r.host.VolumesErr = nil
			if err := call(r, "web_logs", "web_data"); err != nil || r.host.Applies != 1 {
				t.Fatalf("named: %v (applies %d)", err, r.host.Applies)
			}
		})
	}
}

// The update's apply reads the volumes again: a review made before they changed
// is not sent.
func TestUpdateApplyRechecksTheNamedVolumes(t *testing.T) {
	t.Parallel()
	r := madeAgain(t, "h1")
	ctx, named := context.Background(), []string{"web_data", "web_logs"}
	review, err := r.UpdatePull(ctx, "web", "api: k", nil, false, false, named...)
	if err != nil {
		t.Fatal(err)
	}
	r.host.Volumes = append(r.host.Volumes, &agentapi.Volume{Name: "web_new", Stack: "web"})
	if _, err := r.ApplyUpdate(ctx, "web", "api: k", review.Record.RequestID, named...); !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}

// Names sent where nothing is left to take over are refused.
func TestNamingVolumesWithNoTakeOverIsRefused(t *testing.T) {
	t.Parallel()
	r := madeAgain(t, "h1")
	r.host.Volumes, r.host.DataUnknown = nil, nil
	_, err := r.Up(context.Background(), "web", "api: k", false, false, "web_data")
	if !errors.Is(err, hostdeploy.ErrNoTakeOver) && !errors.Is(err, hostdeploy.ErrNeedsTakeOver) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}

// Accepting is the first call of a stack made again: Brine knows nothing of its
// data until it asks the host, which sends no deploy.
func TestAcceptDataIsTheFirstCallOfAStackMadeAgain(t *testing.T) {
	t.Parallel()
	for target, host := range map[string]string{"paired": "h1", "local": ""} {
		t.Run(target, func(t *testing.T) {
			r := madeAgain(t, host)
			ctx := context.Background()
			accept := func(mayBeWriting bool, takeOver ...string) error {
				_, err := r.Accept(ctx, "web", "api: k", []string{"web"}, "web", mayBeWriting, false, takeOver...)
				return err
			}
			// Only the host names the restore, so nothing says its command ended.
			if err := accept(false); !errors.Is(err, ErrMayBeWriting) {
				t.Fatalf("may be writing: %v", err)
			}
			var takeOver *hostdeploy.TakeOverError
			if err := accept(true); !errors.As(err, &takeOver) || strings.Join(takeOver.Volumes, ",") != "web_data,web_logs" {
				t.Fatalf("unnamed: %v", err)
			}
			if r.host.Applies != 0 {
				t.Fatalf("applies %d", r.host.Applies)
			}
			if err := accept(true, takeOver.Volumes...); err != nil || r.host.Applies != 1 {
				t.Fatalf("named: %v (applies %d)", err, r.host.Applies)
			}
		})
	}
}

// A host that says nothing is unknown leaves accept refused, with nothing sent.
func TestAcceptDataWhereTheHostKnowsNothingUnknown(t *testing.T) {
	t.Parallel()
	r := madeAgain(t, "h1")
	r.host.DataUnknown = nil
	_, err := r.Accept(context.Background(), "web", "api: k", []string{"web"}, "web", true, false)
	if !errors.Is(err, hostdeploy.ErrNotUnknown) || r.host.Applies != 0 {
		t.Fatalf("%v (applies %d)", err, r.host.Applies)
	}
}
