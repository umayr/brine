package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"

	"github.com/umayr/brine/internal/api"
	"github.com/umayr/brine/internal/store"
)

// hostStacks asks s's API for an action and reads its answer back as the run it
// tells of. A refusal without a reason word is in Refused as it was said.
type hostStacks struct{ s *Server }

func (h hostStacks) Run(_ *http.Request, stack, _, action, confirm string) api.HostRun {
	body := ""
	if confirm != "" {
		body = fmt.Sprintf(`{"confirm":%q}`, confirm)
	}
	return h.send("POST", stack+"/"+action, body)
}

func (h hostStacks) RunUp(_ *http.Request, stack, _ string, rollback, removeSnapshots bool) api.HostRun {
	return h.send("POST", stack+"/up", fmt.Sprintf(`{"rollback":%t,"remove_snapshots":%t}`, rollback, removeSnapshots))
}

func (h hostStacks) RunJob(_ *http.Request, stack, _, job string, retry bool) api.HostRun {
	return h.send("POST", stack+"/job", fmt.Sprintf(`{"job":%q,"retry_job":%t}`, job, retry))
}

// Remove deletes the stack with its containers.
func (h hostStacks) Remove(_ *http.Request, stack, _, confirm string) api.HostRun {
	return h.send("DELETE", stack, fmt.Sprintf(`{"remove_containers":true,"confirm":%q}`, confirm))
}

var (
	refusedAs    = regexp.MustCompile(`(?:was refused|were not removed) \(([^)]*)\)\. `)
	snapshotLine = regexp.MustCompile(`^(save|restore|remove|expire|keep) .+: \w+$`)
)

func (h hostStacks) send(method, path, body string) (run api.HostRun) {
	name, _, _ := strings.Cut(path, "/")
	host := "local"
	if st, err := h.s.Stacks.Get(store.StackID(name)); err == nil && st.Host != "" {
		host = st.Host
	}
	r := fixtureRequest(method, "/api/stacks/"+host+"/"+path, body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer fixture-token")
	w := httptest.NewRecorder()
	h.s.router.ServeHTTP(w, r)
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		// Run is the ID a job start answers with.
		var answer struct{ Error, Containers, Run string }
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		run.RequestID = answer.Run
		switch code := refusedAs.FindStringSubmatch(answer.Error); {
		case code != nil:
			run.Refused = code[1]
		case answer.Error != "":
			run.Refused = answer.Error
		case w.Code == http.StatusOK || w.Code == http.StatusNoContent:
			run.Outcome, run.ByLabels = "success", answer.Containers != ""
		default:
			run.Refused = fmt.Sprint(w.Code, w.Body)
		}
		return run
	}
	for line := range strings.Lines(w.Body.String()) {
		kind, said, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		first, rest, _ := strings.Cut(said, " ")
		switch {
		case kind == "[brine:done]":
			run.Outcome = "success"
		case kind == "[brine:error]":
			run.Outcome = "failure"
			_, run.Reason, _ = strings.Cut(said, ": ")
		case kind == "[brine:unknown]":
			run.Outcome = "unknown"
			_, run.Reason, _ = strings.Cut(said, ": ")
		case kind != "[brine]":
		case first == "request":
			run.RequestID = rest
		case first == "job":
			run.Jobs = append(run.Jobs, rest)
		case first == "output":
			run.Output = append(run.Output, rest)
		case snapshotLine.MatchString(said):
			run.Snapshots = append(run.Snapshots, said)
		default:
			run.Note = said
		}
	}
	return run
}
