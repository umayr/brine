package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSaveSchedulePkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(snapshot string) (*DillConfig, error) {
		source := fmt.Sprintf("amends \"file://%s\"\nservices { [\"db\"] { image = \"postgres\"; restart = \"no\"\nsnapshot { image = \"alpine\"; save { \"dump\" }; keep { count = 1 }\n%s\n } } }\n", schema, snapshot)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	for schedule, want := range map[string]string{
		`every = 30.min`:                                   `{"every":{"value":1800,"unit":"s"}}`,
		`every = 6.h; at = "02:15"`:                        `{"every":{"value":21600,"unit":"s"},"at":"02:15"}`,
		`at = "03:00"`:                                     `{"at":"03:00"}`,
		`at = "23:59"; day = "sunday"`:                     `{"at":"23:59","day":"sunday"}`,
		`every = 15.min; zone = "Europe/Berlin"`:           `{"every":{"value":900,"unit":"s"},"zone":"Europe/Berlin"}`,
		`at = "07:40"; day = "monday"; zone = "Etc/GMT+2"`: `{"at":"07:40","day":"monday","zone":"Etc/GMT+2"}`,
	} {
		for _, while := range []string{"", "saveWhile = \"running\"\n"} {
			cfg, err := load(while + "schedule { " + schedule + " }")
			if err != nil {
				t.Errorf("%s: %v", schedule, err)
				continue
			}
			if got, err := json.Marshal(cfg.Services["db"].Snapshot.Schedule); err != nil || string(got) != want {
				t.Errorf("%s: %s %v", schedule, got, err)
			}
		}
	}
	cfg, err := load("")
	if err != nil || cfg.Services["db"].Snapshot.Schedule != nil {
		t.Fatal("no schedule: ", err)
	}
	// What is reviewed and signed of a recipe without one is as it was.
	if got, err := json.Marshal(cfg.Services["db"].Snapshot); err != nil || strings.Contains(string(got), "schedule") {
		t.Fatal(string(got), err)
	}
	for _, bad := range []struct{ schedule, want string }{
		{`schedule {}`, `Service db: schedule needs every or at. Write every = 6.h, or at = "07:40".`},
		{`schedule { zone = "UTC" }`, `Service db: schedule needs every or at.`},
		{`schedule { every = 6.h; day = "sunday" }`, `Service db: schedule takes day or every, not both.`},
		{`schedule { day = "sunday" }`, `Service db: schedule with day needs at. Write at = "07:40".`},
		{`schedule { at = "07:40"; zone = "Mars/Base" }`, `service "db" snapshot: "Mars/Base" is not a time zone`},
		{`schedule { at = "07:40"; zone = "Local" }`, `service "db" snapshot: "Local" is not a time zone`},
		{`schedule { at = "07:40"; zone = "" }`, `db`},
		{`schedule { every = 45.min }`, `services["db"].snapshot.schedule.every`},
		{`schedule { at = "7:40" }`, `services["db"].snapshot.schedule.at`},
		{`schedule { at = "07:40"; day = "Sunday" }`, `services["db"].snapshot.schedule.day`},
		// A save has no trigger to ask for, nor to set.
		{`trigger = "manual"; schedule { at = "07:40" }`, `trigger`},
	} {
		if _, err := load(bad.schedule); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: got %v, want %q", bad.schedule, err, bad.want)
		}
	}
}

// What Pkl refuses is refused again of a recipe that is not held to dill.pkl.
func TestSaveScheduleRefused(t *testing.T) {
	t.Parallel()
	period := func(d time.Duration) *GracePeriod { return new(GracePeriod(d / time.Second)) }
	snapshot := &Snapshot{Image: "alpine", Save: []string{"dump"}, Keep: SnapshotKeep{Count: 1}}
	cfg := &DillConfig{Services: map[string]*Service{"db": {Image: "postgres", Snapshot: snapshot}}}
	for _, ok := range []Schedule{
		{Every: period(12 * time.Hour)}, {Every: period(time.Hour), At: "00:15"}, {At: "03:00"},
		{At: "07:40", Day: "saturday", Zone: "America/New_York"},
	} {
		snapshot.Schedule = &ok
		if err := validateLifecycle(cfg); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for want, bad := range map[string]Schedule{
		"needs every or at":  {},
		"not both":           {Every: period(time.Hour), Day: "monday"},
		"with day needs at":  {Day: "monday"},
		"every must be":      {Every: period(45 * time.Minute), At: "07:40"},
		"every must be 15":   {Every: period(0), At: "07:40"},
		"at must be a time":  {At: "7:40"},
		"day must be":        {At: "07:40", Day: "Monday"},
		"is not a time zone": {At: "07:40", Zone: "Europe/Nowhere"},
		`"localtime" is not`: {At: "07:40", Zone: "localtime"},
	} {
		snapshot.Schedule = &bad
		if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), `service "db" snapshot: `) || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want %q", bad, err, want)
		}
	}
}
