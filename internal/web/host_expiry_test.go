package web

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
)

// Dill reports a snapshot passing the keep rule as "keep … kept", which Brine
// words as the expiry it is, in Activity and the events alike.
func TestOldSnapshotExpiryIsWorded(t *testing.T) {
	t.Parallel()
	result, err := protojson.Marshal(&agentapi.DeployResult{Outcome: "succeeded", Resources: []*agentapi.ResourceResult{
		{Resource: &agentapi.DeployResource{Kind: "snapshot", Name: "0123456789abcdef", Service: "web"}, Verb: "keep", State: "kept", Detail: "expired, still stored"}}})
	if err != nil {
		t.Fatal(err)
	}
	rec := &hostdeploy.Record{Outcome: "succeeded", Result: result}
	got := hostdeploy.SnapshotResults(rec)
	if len(got) != 1 || got[0].Operation != "expire" || got[0].State != "expired" || got[0].ID != "0123456789abcdef" {
		t.Fatalf("results: %+v", got)
	}
	var fields []string
	snapshotFields(rec, func(label, value string) { fields = append(fields, label+": "+value) })
	if s := strings.Join(fields, ","); s != "Old snapshot of web: 01234567 expired; its data is still stored" {
		t.Fatal(s)
	}
}
