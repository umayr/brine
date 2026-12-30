//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const (
	logSet    = "made-up-password-77"
	logInFile = "made-up-key-line-one\nmade-up-key-line-two"
)

// logRig has a started run of report, which may be attempted twice.
func logRig(t *testing.T) (*upRig, string, host.SecretGrant) {
	t.Helper()
	recipe := `amends "../dill.pkl"
name = "app"
engine = "docker"
secrets { "api-key" }
jobs { ["report"] {
  image = "busybox"; command { "true" }; trigger = "manual"; attempts = 2; dependsOn { "db" }
  environment { ["PASSWORD"] = "` + logSet + `" }
  secrets { ["api-key"] { uid = ` + strconv.Itoa(os.Getuid()) + `; gid = ` + strconv.Itoa(os.Getgid()) + ` } }
} }
services { ["db"] { image = "busybox"; healthcheck { test { "true" } } } }
`
	r := newUpRig(t, recipe, nil)
	r.timeout = unhurried
	r.set(func(e *upEngine) {
		e.health = func(*upContainer) string { return "healthy" }
		e.hangs = func(c *upContainer) bool { return c.labels["dill.job-stack"] != "" }
	})
	grant := host.SecretGrant{Name: "api-key", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
	if err := r.h.WriteSecret(context.Background(), "app", grant, []byte(logInFile+"\n")); err != nil {
		t.Fatal(err)
	}
	r.up()
	return r, r.startJob(), grant
}

func (r *upRig) wrote(output string) {
	r.set(func(e *upEngine) { e.logs = output })
}

// readLog is JobLog of report, which has to write nothing.
func (r *upRig) readLog(id string) (string, host.JobLogState, error) {
	r.t.Helper()
	files := func() string {
		kept, err := r.h.ReadKeptJobs("app")
		if err != nil {
			r.t.Fatal(err)
		}
		logs, err := filepath.Glob(filepath.Join(r.h.StateDirForTest(), "joblog-*"))
		if err != nil {
			r.t.Fatal(err)
		}
		return kept + strings.Join(logs, " ")
	}
	before := files()
	text, state, err := r.h.JobLog(context.Background(), "app", "report", id)
	if files() != before {
		r.t.Fatal("reading a log wrote something")
	}
	return text, state, err
}

func (r *upRig) logIs(id, want string, state host.JobLogState) {
	r.t.Helper()
	text, got, err := r.readLog(id)
	if err != nil || text != want || got != state {
		r.t.Fatalf("%q %q %v %s; want %q %q", text, got, err, detailOf(err), want, state)
	}
}

func (r *upRig) noLog(id string, reason host.Reason) {
	r.t.Helper()
	text, state, err := r.readLog(id)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != reason || text != "" || state != host.JobLogNone {
		r.t.Fatalf("%q %q %v; want %s", text, state, err, reason)
	}
	for _, value := range []string{logSet, "made-up-key"} {
		if strings.Contains(failure.Detail, value) {
			r.t.Fatal("a value is in the detail")
		}
	}
}

func TestTheLogOfARunningJobHasNoKnownValue(t *testing.T) {
	t.Parallel()
	r, id, _ := logRig(t)
	for name, tc := range map[string]struct{ wrote, want string }{
		"nothing":                     {},
		"only an unfinished line":     {wrote: "password " + logSet},
		"a value on a finished line":  {wrote: "password " + logSet + "\nfine\n", want: "password [redacted]\nfine"},
		"half a value on the last":    {wrote: "fine\npassword " + logSet[:9], want: "fine"},
		"a whole one on the last":     {wrote: "fine\npassword " + logSet, want: "fine"},
		"a value over several lines":  {wrote: "key " + logInFile + "\n", want: "key [redacted]"},
		"one of its lines, then half": {wrote: "made-up-key-line-one\nmade-up-key-li", want: "[redacted]"},
		"a progress line":             {wrote: "fine\n10%\r" + logSet[:9], want: "fine"},
	} {
		t.Run(name, func(t *testing.T) {
			r.wrote(tc.wrote)
			// The two lines of the file are one value or two.
			text, state, err := r.readLog(id)
			if err != nil || state != host.JobLogKept || text != tc.want && strings.ReplaceAll(text, "\n[redacted]", "") != tc.want {
				t.Fatalf("%q %q %v", text, state, err)
			}
		})
	}
}

func TestTheLogOfARunningJobIsCutAsAKeptOne(t *testing.T) {
	t.Parallel()
	r, id, _ := logRig(t)
	// More lines than are kept: the first of those asked for may be a part.
	r.wrote("password " + logSet[9:] + "\n" + strings.Repeat("line\n", 4999) + "last\n")
	r.logIs(id, strings.Repeat("line\n", 4999)+"last", host.JobLogCut)
	// The unfinished one is among those asked for.
	r.wrote("password " + logSet[9:] + "\n" + strings.Repeat("line\n", 4999) + "last\nha")
	r.logIs(id, strings.Repeat("line\n", 4999)+"last", host.JobLogCut)
	// More than is kept: the line that lost its start goes.
	long := strings.Repeat("x", 100) + "\n"
	r.wrote(strings.Repeat(long, 3000) + "password " + logSet + "\n")
	text, state, err := r.readLog(id)
	if err != nil || state != host.JobLogCut || len(text) > 256<<10 || !strings.HasPrefix(text, long) || !strings.HasSuffix(text, "password [redacted]") {
		t.Fatal(state, len(text), err)
	}
	// Nothing but one line that lost its start.
	r.wrote(strings.Repeat("x", 300<<10) + "\n")
	r.logIs(id, "", host.JobLogCut)
}

func TestTheLogOfARunningJobWithoutItsValuesIsNotShown(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*upRig, host.SecretGrant) error{
		"a removed secret file": func(r *upRig, _ host.SecretGrant) error {
			_, err := r.h.RemoveSecret(context.Background(), "app", "api-key")
			return err
		},
		"a replaced secret file": func(r *upRig, grant host.SecretGrant) error {
			return r.h.WriteSecret(context.Background(), "app", grant, []byte("made-up-new-key"))
		},
		"a container that is gone": func(r *upRig, _ host.SecretGrant) error {
			r.set(func(e *upEngine) { delete(e.containers, e.find(jobContainer("report")).id) })
			return nil
		},
		"an engine that does not give it": func(r *upRig, _ host.SecretGrant) error {
			r.set(func(e *upEngine) {
				e.refuse = func(method, path string) bool {
					return method == http.MethodGet && strings.HasSuffix(path, "/logs")
				}
			})
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, id, grant := logRig(t)
			r.wrote("made-up-key-line-one\n")
			if err := change(r, grant); err != nil {
				t.Fatal(err)
			}
			r.noLog(id, host.ReasonLogUnavailable)
		})
	}
}

func TestTheLogOfARunBetweenItsAttempts(t *testing.T) {
	t.Parallel()
	r, id, _ := logRig(t)
	r.wrote("tried with " + logSet + "\n")
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
	stop := r.watchJobs()
	r.finish("report", 1, false)
	run := r.await("report", "waits again", func(run host.JobRunRecord) bool {
		return run.State == host.JobRunWaiting && run.Attempt == 1 && run.WaitsFor != nil
	})
	r.logIs(id, "tried with [redacted]", host.JobLogKept)
	// Once it has ended, it is what was kept.
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "healthy" } })
	r.runs("report", 2)
	r.finish("report", 0, false)
	if run = r.ran("report"); run.Log != host.JobLogKept {
		t.Fatalf("%+v", run)
	}
	stop()
	r.wrote("another\n")
	r.logIs(id, "tried with [redacted]", host.JobLogKept)
}

func TestARunThatHasNotBegunHasNoLog(t *testing.T) {
	t.Parallel()
	r := startRig(t, startRecipe)
	r.set(func(e *upEngine) { e.health = func(*upContainer) string { return "starting" } })
	id := r.startJob()
	if run := r.latest("report"); run.State != host.JobRunWaiting || run.Attempt != 0 {
		t.Fatalf("%+v", run)
	}
	r.noLog(id, host.ReasonNotFound)
	r.noLog(newID(), host.ReasonNotFound)
}
