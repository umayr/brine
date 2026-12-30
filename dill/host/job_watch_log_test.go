//go:build linux || darwin

package host_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// The log is kept long after the request is gone, by a Host that never saw it:
// it holds no value of the environment, of the command or of a secret file.
func TestAJobLogHasNoKnownValue(t *testing.T) {
	t.Parallel()
	const (
		set    = "made-up-password-77"
		inFile = "made-up-key-line-one\nmade-up-key-line-two"
	)
	recipe := `amends "../dill.pkl"
name = "app"
engine = "docker"
secrets { "api-key" }
jobs { ["report"] {
  image = "busybox"
  command { "report"; "--token=" + read("env:TOKEN"); "--loud" }
  environment { ["PASSWORD"] = "` + set + `" }
  secrets { ["api-key"] { uid = ` + strconv.Itoa(os.Getuid()) + `; gid = ` + strconv.Itoa(os.Getgid()) + ` } }
  trigger = "manual"
} }
`
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.vars["TOKEN"] = startToken
	r.set(func(e *upEngine) {
		e.hangs = func(c *upContainer) bool { return c.labels["dill.job-stack"] != "" }
		e.logs = "token " + startToken + "\npassword " + set + "\nkey " + inFile + "\nwhole --token=" + startToken + "\nfine\n"
	})
	grant := host.SecretGrant{Name: "api-key", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	if err := r.h.WriteSecret(context.Background(), "app", grant, []byte(inFile+"\n")); err != nil {
		t.Fatal(err)
	}
	r.up()
	r.startJob()
	// Brine writes it before every start, and that takes no log away.
	if err := r.h.WriteSecret(context.Background(), "app", grant, []byte(inFile+"\n")); err != nil {
		t.Fatal(err)
	}
	records := func() string {
		t.Helper()
		kept, err := r.h.ReadKeptJobs("app")
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{set, startToken, "made-up-key"} {
			if strings.Contains(kept, value) {
				t.Fatal("a value is in the records")
			}
		}
		return kept
	}
	if kept := records(); !strings.Contains(kept, `"places"`) || !strings.Contains(kept, `"api-key"`) {
		t.Fatal(kept)
	}
	h, err := host.Open(context.Background(), r.options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	watchJobs(t, h)
	r.finish("report", 0, false)
	run := r.ran("report")
	want := "token [redacted]\npassword [redacted]\nkey [redacted]\nwhole --token=[redacted]\nfine"
	if text := r.logOf("report", run); run.Log != host.JobLogKept || text != want && text != strings.Replace(want, "key [redacted]", "key [redacted]\n[redacted]", 1) {
		t.Fatalf("%s %q", run.Log, text)
	}
	// What is kept to find them goes with the run's end.
	if kept := records(); strings.Contains(kept, `"places"`) || strings.Contains(kept, "PASSWORD") {
		t.Fatal(kept)
	}
}

// Without one of the values nothing is kept.
func TestAJobLogWithoutItsValuesIsUnavailable(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*upRig, host.SecretGrant) error{
		"removed": func(r *upRig, _ host.SecretGrant) error {
			_, err := r.h.RemoveSecret(context.Background(), "app", "api-key")
			return err
		},
		// The job goes on with the old value, which is nowhere to be read.
		"replaced": func(r *upRig, grant host.SecretGrant) error {
			return r.h.WriteSecret(context.Background(), "app", grant, []byte("made-up-new-key"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			jobLogWithoutAValue(t, change)
		})
	}
}

func jobLogWithoutAValue(t *testing.T, change func(*upRig, host.SecretGrant) error) {
	t.Helper()
	recipe := `amends "../dill.pkl"
name = "app"
engine = "docker"
secrets { "api-key" }
jobs { ["report"] {
  image = "busybox"; command { "true" }; trigger = "manual"
  secrets { ["api-key"] { uid = ` + strconv.Itoa(os.Getuid()) + `; gid = ` + strconv.Itoa(os.Getgid()) + ` } }
} }
`
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.set(func(e *upEngine) {
		e.hangs = func(c *upContainer) bool { return c.labels["dill.job-stack"] != "" }
		e.logs = "made-up-key\n"
	})
	grant := host.SecretGrant{Name: "api-key", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	if err := r.h.WriteSecret(context.Background(), "app", grant, []byte("made-up-key")); err != nil {
		t.Fatal(err)
	}
	r.up()
	id := r.startJob()
	if err := change(r, grant); err != nil {
		t.Fatal(err)
	}
	r.watchJobs()
	r.finish("report", 0, false)
	if run := r.ran("report"); run.State != host.JobRunSucceeded || run.Log != host.JobLogUnavailable {
		t.Fatalf("%+v", run)
	}
	_, _, err := r.h.JobLog(context.Background(), "app", "report", id)
	if failure, ok := err.(*host.Error); !ok || failure.Reason != host.ReasonNotFound {
		t.Fatal(err)
	}
}
