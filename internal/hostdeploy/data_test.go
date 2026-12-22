package hostdeploy

import (
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

func restoreRecord(t *testing.T, outcome, state string, host *[]Unknown) *Record {
	t.Helper()
	req, err := protojson.Marshal(&agentapi.DeployRequest{Restore: map[string]string{"web": "snap"}})
	if err != nil {
		t.Fatal(err)
	}
	result := &agentapi.DeployResult{Outcome: outcome}
	if state != "" {
		result.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "snap", Service: "web"}, Verb: "restore", State: state}}
	}
	data, err := protojson.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return &Record{RequestID: "r1", Host: "h", CreatedAt: time.Now(), State: StateRecorded, Outcome: outcome, Request: req, Result: data, HostUnknown: host}
}

// The command may still be writing unless Dill says the restore succeeded or
// failed, whatever the request's outcome.
func TestMayBeWritingUnlessTheRestoreEnded(t *testing.T) {
	for _, c := range []struct {
		outcome, state string
		writing        bool
	}{
		{OutcomeFailed, "failed", false},
		{OutcomeUnknown, "failed", false},
		{OutcomeUnknown, "done", false},
		{OutcomeFailed, "unknown", true},
		{OutcomeUnknown, "unknown", true},
		{OutcomeCancelled, "unknown", true},
		{OutcomeFailed, "", true},
		{OutcomeUnknown, "", true},
	} {
		got := DataUnknown([]*Record{restoreRecord(t, c.outcome, c.state, nil)}, "h")
		if len(got) != 1 || got[0].MayBeWriting != c.writing {
			t.Errorf("%s/%q: %+v, want writing %v", c.outcome, c.state, got, c.writing)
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

// Dill's proof that the command ended takes back the warning, whatever the
// restore's state; its absence proves nothing.
func TestMayBeWritingUnlessStoppedIsReported(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		rec := restoreRecord(t, OutcomeUnknown, "unknown", nil)
		res := ResultOf(rec)
		res.Resources[0].Stopped = stopped
		data, err := protojson.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		rec.Result = data
		if got := DataUnknown([]*Record{rec}, "h"); len(got) != 1 || got[0].MayBeWriting == stopped {
			t.Errorf("stopped %v: %+v", stopped, got)
		}
	}
}
