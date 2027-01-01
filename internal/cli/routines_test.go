package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// routineBrine has one routine, whose plan and end are as given.
func routineBrine(t *testing.T, planned, ended string, starts *int) brine {
	t.Helper()
	item := func(state string) string {
		return `{"step":0,"action":"restart","stack":"web","host":"nas","state":"` + state + `","changes":["restart container web"]}`
	}
	read := func(run string) string {
		state, items, _ := strings.Cut(run, " ")
		return `{"id":"rtn_1","name":"Nightly backup","steps":[{"action":"restart","on":["nas/web"]}],"runs":[{"id":"run_1","state":"` + state + `","items":[` + item(items) + `]}]}`
	}
	return serve(t, map[string]http.HandlerFunc{
		"GET /api/routines": says(200, `{"routines":[`+read("done succeeded")+`]}`),
		"GET /api/routines/rtn_1": func(w http.ResponseWriter, r *http.Request) {
			if *starts == 0 {
				says(200, read(planned))(w, r)
				return
			}
			says(200, read(ended))(w, r)
		},
		"POST /api/routines/rtn_1/plan": says(202, `{"run":"run_1"}`),
		"POST /api/routines/rtn_1/start": func(w http.ResponseWriter, r *http.Request) {
			*starts++
			says(202, `{"run":"run_1"}`)(w, r)
		},
	})
}

func TestRoutines(t *testing.T) {
	var starts int
	b := routineBrine(t, "planned planned", "done succeeded", &starts)
	if got := b.run("routines"); got.code != exitDone || !strings.Contains(got.out, "Nightly backup") || !strings.Contains(got.out, "restart nas/web") {
		t.Errorf("%+v", got)
	}
}

func TestRunARoutineWhosePlanWasStopped(t *testing.T) {
	var starts int
	b := routineBrine(t, "stopped not_run", "", &starts)
	if got := b.run("run", "Nightly backup", "--yes"); got.code != exitRefused || starts != 0 || !strings.Contains(got.out, "The run was stopped.") {
		t.Errorf("%+v, started %d times", got, starts)
	}
}

func TestRunARoutine(t *testing.T) {
	for name, c := range map[string]struct {
		planned, ended string
		code, starts   int
	}{
		"done":    {"planned planned", "done succeeded", exitDone, 1},
		"failed":  {"planned planned", "failed failed", exitFailed, 1},
		"refused": {"planned planned", "failed refused", exitRefused, 1},
		"unknown": {"planned planned", "failed unknown", exitUnknown, 1},
		"blocked": {"blocked refused", "", exitRefused, 0},
	} {
		var starts int
		b := routineBrine(t, c.planned, c.ended, &starts)
		got := b.run("run", "Nightly backup", "--yes")
		if got.code != c.code || starts != c.starts || !strings.Contains(got.out, "nas/web") {
			t.Errorf("%s: %+v, started %d times", name, got, starts)
		}
	}
}

// Nothing is sent without a yes, and an unknown routine is not planned.
func TestRunARoutineAsksFirst(t *testing.T) {
	var starts int
	b := routineBrine(t, "planned planned", "done succeeded", &starts)
	if got := b.run("run", "Nightly backup"); got.code != exitRefused || starts != 0 || !strings.Contains(got.err, "--yes") {
		t.Errorf("%+v", got)
	}
	if got := b.run("run", "weekly", "--yes"); got.code != exitRefused || starts != 0 || !strings.Contains(got.err, `there is no routine \"weekly\"`) && !strings.Contains(got.err, `there is no routine "weekly"`) {
		t.Errorf("%+v", got)
	}
}

// A run that asks ends the watch with the command that answers it, and answer
// names the question it saw.
func TestAnswerARoutine(t *testing.T) {
	var starts int
	var sent []string
	run := func(state, item string) string {
		return `{"id":"run_1","state":"` + state + `","question":{"number":2,"item":0},"items":[{"step":0,"action":"restart","stack":"web","host":"nas","state":"` + item + `"}]}`
	}
	now := "asking"
	read := func(w http.ResponseWriter, r *http.Request) {
		state, item := now, "failed"
		if starts == 0 && now == "planned" {
			state, item = "planned", "planned"
		}
		// A scheduled time that was skipped is listed before the run that asks.
		says(200, `{"id":"rtn_1","name":"Nightly backup","runs":[{"id":"run_2","state":"skipped","items":[]},`+run(state, item)+`]}`)(w, r)
	}
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/routines": func(w http.ResponseWriter, r *http.Request) {
			says(200, `{"routines":[{"id":"rtn_1","name":"Nightly backup","runs":[{"id":"run_2","state":"skipped","items":[]},`+run(now, "failed")+`]}]}`)(w, r)
		},
		"GET /api/routines/rtn_1": read,
		"POST /api/routines/rtn_1/runs/run_1/answer": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			sent = append(sent, string(body))
			now = "failed"
			says(202, `{"run":"run_1"}`)(w, r)
		},
	})
	if got := b.run("answer", "Nightly backup", "retry"); got.code != exitUse || len(sent) != 0 {
		t.Errorf("no such answer: %+v %v", got, sent)
	}
	got := b.run("answer", "Nightly backup", "skip")
	if got.code != exitFailed || len(sent) != 1 || !strings.Contains(sent[0], `"question":2`) || !strings.Contains(sent[0], `"answer":"skip"`) || !strings.Contains(sent[0], `"item":0`) {
		t.Errorf("skip: %+v %v", got, sent)
	}
	if got := b.run("answer", "Nightly backup", "skip"); got.code != exitRefused || len(sent) != 1 {
		t.Errorf("nothing asks: %+v", got)
	}
	now = "asking"
	if got := b.run("routines"); !strings.Contains(got.out, "skipped") {
		t.Errorf("%+v", got)
	}
}
