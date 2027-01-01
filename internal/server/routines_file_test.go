package server

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"testing"

	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/testutil"
)

// A routine of the settings file is read with the stacks as they are, takes the
// place of a saved one of its name, and cannot be changed or deleted.
func TestRoutinesOfTheSettingsFile(t *testing.T) {
	t.Parallel()
	s, _, _, _ := dispatcherServer(t)
	own, err := s.routines.Save(routines.Routine{Name: "nightly", Steps: []routines.Step{{Action: routines.Stop,
		On: []routines.Target{{Stack: "example", Identity: "example", TargetID: "local"}}}}})
	testutil.OK(t, err)
	file := &settingsfile.File{Path: "/config/brine.pkl", Routines: map[string]settingsfile.Routine{"nightly": {
		Schedule: &settingsfile.Schedule{At: "04:00"},
		Steps:    []settingsfile.Step{{Restart: []string{"local/example", "local/not-there"}, OnFailure: "continue"}},
	}}}
	s = remake(t, s, func(d *Deps) { d.Settings = file })

	all, err := s.routines.List()
	if err != nil || len(all) != 1 || !all[0].FromFile || all[0].ID == own.ID || all[0].Schedule == nil || all[0].Schedule.Zone == "" {
		t.Fatalf("%+v %v", all, err)
	}
	r := all[0]
	if on := r.Steps[0].On; on[0].Stack != "example" || on[0].TargetID == "" || on[1].Identity != "" {
		t.Fatalf("stacks: %+v", on)
	}
	if _, err := s.routines.Save(r.Routine); err != settingsfile.ErrSet {
		t.Errorf("changed: %v", err)
	}
	if _, err := s.routines.Save(routines.Routine{Name: "nightly", Steps: r.Steps}); err != settingsfile.ErrSet {
		t.Errorf("saved beside one of its name: %v", err)
	}
	if err := s.routines.Delete(r.ID, r.Version); err != settingsfile.ErrSet {
		t.Errorf("deleted: %v", err)
	}
	again, err := s.routines.List()
	if err != nil || again[0].Version != r.Version {
		t.Fatalf("another version at each read: %+v %v", again, err)
	}
	// A stack that is not there is refused when a run comes to it.
	planned := planRoutine(t, s, r.ID)
	if planned.State != routines.Blocked || planned.Items[1].Reason != "stack_gone" {
		t.Errorf("plan: %+v", planned)
	}
	// Without the file, the saved one is there again.
	s = remake(t, s, func(d *Deps) { d.Settings = &settingsfile.File{} })
	if all, err = s.routines.List(); err != nil || len(all) != 1 || all[0].ID != own.ID {
		t.Fatalf("without the file: %+v %v", all, err)
	}
}

// The address of a routine of the settings file goes when the file no longer has
// the routine, so that a later one of its name does not take the old secret.
func TestTheWebhookOfAFileRoutineGoesWithIt(t *testing.T) {
	t.Parallel()
	s, _, _, _ := dispatcherServer(t)
	one := settingsfile.Routine{Steps: []settingsfile.Step{{Restart: []string{"local/example"}}}}
	both := &settingsfile.File{Path: "/config/brine.pkl", Routines: map[string]settingsfile.Routine{"stays": one, "goes": one}}
	s = remake(t, s, func(d *Deps) { d.Settings = both })
	own, err := s.routines.Save(routines.Routine{Name: "own", Steps: []routines.Step{{Action: routines.Stop,
		On: []routines.Target{{Stack: "example", Identity: "example", TargetID: "local"}}}}})
	testutil.OK(t, err)
	all, err := s.routines.List()
	testutil.OK(t, err)
	ids := map[string]string{}
	for _, r := range all {
		ids[r.Name] = r.ID
		_, _, err := s.webhooks.AddRoutineHook(t.Context(), r.ID, r.Name)
		testutil.OK(t, err)
	}
	s = remake(t, s, func(d *Deps) {
		d.Settings = &settingsfile.File{Path: both.Path, Routines: map[string]settingsfile.Routine{"stays": one}}
	})
	ctx, stop := context.WithCancel(t.Context())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	testutil.OK(t, err)
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx, listener) }()
	defer func() { stop(); <-ran }()
	// Answered once everything that a start does has been done.
	answered, err := http.Get("http://" + listener.Addr().String() + "/login")
	testutil.OK(t, err)
	answered.Body.Close()
	for name, want := range map[string]bool{"stays": true, "own": true, "goes": false} {
		hook, err := s.webhooks.RoutineHook(t.Context(), cmp.Or(ids[name], own.ID))
		testutil.OK(t, err)
		if (hook != nil) != want {
			t.Errorf("%s: %+v", name, hook)
		}
	}
}
