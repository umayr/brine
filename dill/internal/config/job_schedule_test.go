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

func TestJobSchedulePkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	load := func(job string) (*DillConfig, error) {
		source := fmt.Sprintf("amends \"file://%s\"\njobs { [\"backup\"] { image = \"alpine\"; command { \"true\" }\n%s\n } }\nservices { [\"web\"] { image = \"nginx\" } }\n", schema, job)
		path := filepath.Join(t.TempDir(), "compose.pkl")
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(context.Background(), path)
	}
	const manual = "trigger = \"manual\"\n"
	for schedule, want := range map[string]string{
		`every = 30.min`:                                   `{"every":{"value":1800,"unit":"s"}}`,
		`every = 60.min`:                                   `{"every":{"value":3600,"unit":"s"}}`,
		`every = 6.h; at = "02:15"`:                        `{"every":{"value":21600,"unit":"s"},"at":"02:15"}`,
		`at = "07:40"`:                                     `{"at":"07:40"}`,
		`at = "23:59"; day = "sunday"`:                     `{"at":"23:59","day":"sunday"}`,
		`every = 15.min; zone = "Europe/Berlin"`:           `{"every":{"value":900,"unit":"s"},"zone":"Europe/Berlin"}`,
		`at = "00:00"; zone = "UTC"`:                       `{"at":"00:00","zone":"UTC"}`,
		`at = "07:40"; day = "monday"; zone = "Etc/GMT+2"`: `{"at":"07:40","day":"monday","zone":"Etc/GMT+2"}`,
	} {
		cfg, err := load(manual + "schedule { " + schedule + " }")
		if err != nil {
			t.Errorf("%s: %v", schedule, err)
			continue
		}
		if got, err := json.Marshal(cfg.Jobs["backup"].Schedule); err != nil || string(got) != want {
			t.Errorf("%s: %s %v", schedule, got, err)
		}
	}
	cfg, err := load(manual)
	if err != nil || cfg.Jobs["backup"].Schedule != nil {
		t.Fatal("no schedule: ", err)
	}
	for _, bad := range []struct{ job, want string }{
		{manual + `schedule {}`, `Job backup: schedule needs every or at. Write every = 6.h, or at = "07:40".`},
		{manual + `schedule { zone = "UTC" }`, `Job backup: schedule needs every or at.`},
		{manual + `schedule { every = 6.h; day = "sunday" }`, `Job backup: schedule takes day or every, not both.`},
		{manual + `schedule { every = 6.h; at = "02:15"; day = "sunday" }`, `Job backup: schedule takes day or every, not both.`},
		{manual + `schedule { day = "sunday" }`, `Job backup: schedule with day needs at. Write at = "07:40".`},
		{`schedule { at = "07:40" }`, `Job backup: only a manual job can have a schedule. Write trigger = "manual"`},
		{manual + `schedule { at = "07:40"; zone = "Mars/Base" }`, `job "backup": "Mars/Base" is not a time zone: write an IANA name`},
		{manual + `schedule { at = "07:40"; zone = "Local" }`, `job "backup": "Local" is not a time zone`},
		{manual + `schedule { at = "07:40"; zone = "" }`, `backup`},
		{manual + `schedule { every = 45.min }`, `jobs["backup"].schedule.every`},
		{manual + `schedule { every = 24.h }`, `jobs["backup"].schedule.every`},
		{manual + `schedule { at = "7:40" }`, `jobs["backup"].schedule.at`},
		{manual + `schedule { at = "24:00" }`, `jobs["backup"].schedule.at`},
		{manual + `schedule { at = "07:40"; day = "Sunday" }`, `jobs["backup"].schedule.day`},
	} {
		if _, err := load(bad.job); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: got %v, want %q", bad.job, err, bad.want)
		}
	}
}

// What Pkl refuses is refused again of a recipe that is not held to dill.pkl.
func TestJobScheduleRefused(t *testing.T) {
	t.Parallel()
	period := func(d time.Duration) *GracePeriod { return new(GracePeriod(d / time.Second)) }
	job := &Job{Image: "alpine", Command: []string{"true"}, Trigger: "manual"}
	cfg := &DillConfig{Jobs: map[string]*Job{"backup": job}}
	for _, ok := range []Schedule{
		{Every: period(12 * time.Hour)}, {Every: period(time.Hour), At: "00:15"}, {At: "07:40"},
		{At: "07:40", Day: "saturday", Zone: "America/New_York"},
	} {
		job.Schedule = &ok
		if err := validateLifecycle(cfg); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for want, bad := range map[string]Schedule{
		"needs every or at":   {},
		"not both":            {Every: period(time.Hour), Day: "monday"},
		"with day needs at":   {Day: "monday"},
		"every must be":       {Every: period(45 * time.Minute), At: "07:40"},
		"every must be 15":    {Every: period(0), At: "07:40"},
		"at must be a time":   {At: "7:40"},
		"day must be":         {At: "07:40", Day: "Monday"},
		"is not a time zone":  {At: "07:40", Zone: "Europe/Nowhere"},
		`"localtime" is not`:  {At: "07:40", Zone: "localtime"},
		`"../UTC" is not`:     {At: "07:40", Zone: "../UTC"},
		`"/etc/passwd" is no`: {At: "07:40", Zone: "/etc/passwd"},
	} {
		job.Schedule = &bad
		if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), `job "backup": `) || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: got %v, want %q", bad, err, want)
		}
	}
	job.Trigger, job.Schedule = "", &Schedule{At: "07:40"}
	if err := validateLifecycle(cfg); err == nil || !strings.Contains(err.Error(), `job "backup": only a manual job`) {
		t.Error(err)
	}
}
