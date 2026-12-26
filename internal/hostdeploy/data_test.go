package hostdeploy

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

func restoreRecord(t *testing.T, outcome Outcome, state string, host *[]Unknown) *Record {
	t.Helper()
	req, err := protojson.Marshal(&agentapi.DeployRequest{Restore: map[string]string{"web": "snap"}})
	if err != nil {
		t.Fatal(err)
	}
	result := &agentapi.DeployResult{Outcome: string(outcome)}
	if state != "" {
		result.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "snap", Service: "web"}, Verb: "restore", State: state}}
	}
	data, err := protojson.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return &Record{RequestID: "r1", Host: "h", CreatedAt: time.Now(), State: StateRecorded, Outcome: outcome, Request: req, Result: data, HostUnknown: host}
}

// The command may still be writing unless Dill says it stopped, whatever the
// restore's state and the request's outcome.
func TestMayBeWritingUnlessStoppedIsReported(t *testing.T) {
	t.Parallel()
	for _, outcome := range []Outcome{OutcomeFailed, OutcomeUnknown, OutcomeCancelled} {
		for _, state := range []string{"failed", "done", "unknown", ""} {
			for _, stopped := range []bool{false, true} {
				if state == "" && stopped {
					continue // no resource to report it on
				}
				rec := restoreRecord(t, outcome, state, nil)
				res := ResultOf(rec)
				if stopped {
					res.Resources[0].Stopped = true
				}
				data, err := protojson.Marshal(res)
				if err != nil {
					t.Fatal(err)
				}
				rec.Result = data
				if got := DataUnknown([]*Record{rec}, "h"); len(got) != 1 || got[0].MayBeWriting == stopped {
					t.Errorf("%s/%q stopped %v: %+v", outcome, state, stopped, got)
				}
			}
		}
	}
	// What the host calls unknown that the records do not explain.
	host := []Unknown{{Service: "db", RequestID: "other"}, {Service: "web", RequestID: "other"}}
	for _, u := range DataUnknown([]*Record{restoreRecord(t, OutcomeFailed, "failed", &host)}, "h") {
		if !u.MayBeWriting {
			t.Errorf("%s: %+v", u.Service, u)
		}
	}
}
