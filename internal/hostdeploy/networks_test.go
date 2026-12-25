package hostdeploy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
)

// A network is named as external by a stack's last deploy that succeeded and by
// what was planned since, on that engine only.
func TestExternalNetworks(t *testing.T) {
	records := filepath.Join(t.TempDir(), "records")
	s := Bare(t, dir{}, NewStore(records), nil)
	n := 0
	save := func(stack, engine string, state State, outcome Outcome, age time.Duration, networks ...string) {
		t.Helper()
		var changes []*agentapi.PlannedChange
		for _, name := range networks {
			changes = append(changes, &agentapi.PlannedChange{Resource: &agentapi.DeployResource{Kind: "network", Name: name}, Verb: "none", External: true})
		}
		plan, err := protojson.Marshal(&agentapi.DeployPlan{Changes: changes})
		if err != nil {
			t.Fatal(err)
		}
		n++
		if err := s.Store.Save(&Record{RequestID: strings.Repeat("0", 31) + string(rune('0'+n)), Stack: stack, Host: "h", EngineID: engine,
			CreatedAt: time.Now().Add(-age), State: state, Outcome: outcome, Plan: plan}); err != nil {
			t.Fatal(err)
		}
	}
	save("app", "e1", StateRecorded, OutcomeSucceeded, 3*time.Hour, "dropped")
	save("app", "e1", StateRecorded, OutcomeSucceeded, 2*time.Hour, "lan")
	save("app", "e1", StateReviewed, "", time.Hour, "lan", "next")
	save("web", "e1", StateRecorded, OutcomeSucceeded, time.Hour, "lan")
	save("web", "e2", StateRecorded, OutcomeSucceeded, time.Hour, "elsewhere")
	stacks := map[string]time.Time{"app": {}, "web": {}, "never": {}}

	got, err := s.ExternalNetworks("e1", stacks)
	want := map[string][]string{"lan": {"app", "web"}, "next": {"app"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, %v", got, err)
	}
	// What cannot be read is not taken to name nothing.
	if err := os.WriteFile(filepath.Join(records, "web", strings.Repeat("f", 32)+".json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExternalNetworks("e1", stacks); err == nil {
		t.Fatal("an unreadable record was passed over")
	}
}
