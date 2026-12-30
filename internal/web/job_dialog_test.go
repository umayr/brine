package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

func TestJobDialog(t *testing.T) {
	t.Parallel()
	running := func(id, name, on string) hostdeploy.HeldRun {
		return hostdeploy.HeldRun{ID: id, Job: name, OnDeploy: on, Usual: 6 * time.Minute, Started: time.Now().Add(-4 * time.Minute)}
	}
	render := func(action hostdeploy.Action, runs ...hostdeploy.HeldRun) string {
		w := httptest.NewRecorder()
		(&Handler{}).render(w, "job-dialog", newJobDialog(runs, action))
		return w.Body.String()
	}
	for _, c := range []struct {
		action      hostdeploy.Action
		runs        []hostdeploy.HeldRun
		says, never []string
	}{
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{running("a1", "media-sync", "ask")},
			says: []string{">media-sync is running</h2>", "This deploy replaces what it uses. It started <span", "and usually takes 6 min.", ">Cancel<", ">Wait for it<", `data-job-runs="a1">Restart job<`}},
		{action: hostdeploy.ActionStop, runs: []hostdeploy.HeldRun{running("a1", "media-sync", "ask")}, says: []string{"This stops what it uses.", ">Stop job<"}, never: []string{"Restart job"}},
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{running("a1", "media-sync", "wait")}, says: []string{">Cancel<", ">Wait for it<"}, never: []string{"Restart job", `data-job-choice="restart"`}},
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{running("a1", "media-sync", "ask"), running("b2", "scan", "ask")},
			says: []string{">2 jobs are running</h2>", "replaces what they use", "<b>media-sync</b>", "<b>scan</b>", ">Wait for them<", `data-job-runs="a1 b2">Restart jobs<`}},
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{running("a1", "scan", "ask"), running("b2", "scan", "ask")},
			says: []string{">scan is running</h2>", ">Wait for it<", ">Restart job<", `data-job-runs="a1 b2"`}},
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{running("a1", "media-sync", "ask"), running("b2", "scan", "wait")},
			says: []string{">Wait for them<"}, never: []string{`data-job-choice="restart"`}},
		{action: hostdeploy.ActionUp, runs: []hostdeploy.HeldRun{{ID: "a1", Job: "scan", OnDeploy: "ask"}}, says: []string{"This deploy replaces what it uses.</p>"}, never: []string{"started", "usually"}},
	} {
		body := render(c.action, c.runs...)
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
