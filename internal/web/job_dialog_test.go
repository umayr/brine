package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

func TestJobDialog(t *testing.T) {
	t.Parallel()
	running := func(name string, on host.JobOnDeploy) StackJob {
		return StackJob{JobStatus: host.JobStatus{Name: name, OnDeploy: on, Usual: 6 * time.Minute, Current: &host.JobRunRecord{Started: time.Now().Add(-4 * time.Minute)}}}
	}
	render := func(jobs ...StackJob) string {
		w := httptest.NewRecorder()
		(&Handler{}).render(w, "job-dialog", newJobDialog(jobs))
		return w.Body.String()
	}
	for _, c := range []struct {
		jobs        []StackJob
		says, never []string
	}{
		{jobs: []StackJob{running("media-sync", host.JobAsk)}, says: []string{">media-sync is running</h2>", "This deploy replaces what it uses. It started <span", "and usually takes 6 min.", ">Cancel<", ">Wait for it<", ">Restart job<"}},
		{jobs: []StackJob{running("media-sync", host.JobWait)}, says: []string{">Cancel<", ">Wait for it<"}, never: []string{"Restart job", `data-job-choice="restart"`}},
		{jobs: []StackJob{running("media-sync", host.JobAsk), running("scan", host.JobRestart)}, says: []string{">2 jobs are running</h2>", "replaces what they use", "<b>media-sync</b>", "<b>scan</b>", ">Wait for them<", ">Restart jobs<"}},
		{jobs: []StackJob{running("media-sync", host.JobAsk), running("scan", host.JobWait)}, says: []string{">Wait for them<"}, never: []string{`data-job-choice="restart"`}},
		{jobs: []StackJob{{JobStatus: host.JobStatus{Name: "scan"}}}, says: []string{"This deploy replaces what it uses.</p>"}, never: []string{"started", "usually"}},
	} {
		body := render(c.jobs...)
		for _, want := range c.says {
			if !strings.Contains(body, want) {
				t.Errorf("no %q in %s", want, body)
			}
		}
		for _, never := range c.never {
			if strings.Contains(body, never) {
				t.Errorf("%q in %s", never, body)
			}
		}
	}
}
