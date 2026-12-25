package hosttest

import (
	"encoding/json"
)

import (
	"fmt"
	"github.com/umayr/brine/internal/hostdeploy"
	"strings"
	"time"
)

var recordSeq int

// RevID is a made-up revision of a deploy record.
func RevID(n int) string { return strings.Repeat(fmt.Sprintf("%x", n), 64) }

// Record is a deploy record sent ago before now, as the service saves it.
func Record(host string, action hostdeploy.Action, outcome hostdeploy.Outcome, source, rev string, ago time.Duration, result string) *hostdeploy.Record {
	recordSeq++
	sent := time.Now().UTC().Add(-ago)
	rec := &hostdeploy.Record{
		Version: 1, RequestID: fmt.Sprintf("%032x", recordSeq), Stack: "demo", Host: host, Action: action,
		CreatedAt: sent.Add(-time.Minute), SentAt: &sent, Source: source, Revision: rev,
		State: hostdeploy.StateRecorded, Outcome: outcome,
	}
	if outcome == "" {
		rec.State = hostdeploy.StateSending
	}
	if result != "" {
		rec.Result = json.RawMessage(result)
	}
	return rec
}
