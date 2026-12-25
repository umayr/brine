package hostdeploy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

var savedAt = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// fill sets everything v holds, a string to the name of its field.
func fill(t *testing.T, name string, v reflect.Value) {
	switch at := v.Addr().Interface().(type) {
	case *time.Time:
		*at = savedAt
		return
	case *json.RawMessage:
		*at = json.RawMessage(`{"of": "` + name + `"}`)
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(name)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, name, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, name, v.Index(0))
	case reflect.Map:
		v.Set(reflect.ValueOf(map[string]string{"key": name}).Convert(v.Type()))
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Type().Field(i).Name, v.Field(i))
		}
	default:
		t.Fatalf("%s has a kind this test does not know", name)
	}
}

// A record is read by later and earlier releases, so its file stays as it is.
func TestRecordFile(t *testing.T) {
	var rec Record
	fill(t, "", reflect.ValueOf(&rec).Elem())
	rec.RequestID, rec.Stack = strings.Repeat("a", 32), "web"
	s := NewStore(t.TempDir())
	s.now = func() time.Time { return savedAt }
	if err := s.Save(&rec); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(s.dir, "web", rec.RequestID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "record.json", got)
	read, err := s.Load("web", rec.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.MarshalIndent(read, "", "  ")
	if err != nil || !bytes.Equal(again, got) {
		t.Errorf("read back as %s, %v", again, err)
	}
}

// What each action asks of the host and what Brine saves of the answer, a line
// each: the request ID and the times are left out.
func TestPlansAsSaved(t *testing.T) {
	const earlier = "0123456789abcdef0123456789abcdef"
	restore := map[string]string{"db": "s1"}
	var out bytes.Buffer
	for _, tc := range []struct {
		name string
		ask  func(*PlanInput)
	}{
		{"up", func(in *PlanInput) {}},
		{"up with what the host can", func(in *PlanInput) {
			in.Action, in.RollbackIfSupported, in.RemoveSnapshotsIfSupported = ActionUp, true, true
		}},
		{"up with all it can", func(in *PlanInput) {
			in.Rollback, in.RemoveSnapshots, in.SkipSnapshots, in.Recreate, in.Timeout = true, true, []string{"db"}, true, time.Minute
		}},
		{"up without what left the recipe", func(in *PlanInput) { in.RemoveServices, in.RollbackIfSupported = true, true }},
		{"update that pulls as it applies", func(in *PlanInput) { in.Action, in.Rollback = ActionUpdate, true }},
		{"update that has pulled", func(in *PlanInput) { in.Action, in.Pulled, in.RemoveSnapshotsIfSupported = ActionUpdate, true, true }},
		{"start", func(in *PlanInput) { in.Action, in.Timeout = ActionStart, time.Minute }},
		{"stop of a service", func(in *PlanInput) { in.Action, in.Services, in.Timeout = ActionStop, []string{"db"}, time.Minute }},
		{"stop by labels", func(in *PlanInput) { in.Action, in.Source = ActionStop, Source{} }},
		{"restart", func(in *PlanInput) { in.Action, in.Services = ActionRestart, []string{"db", "web"} }},
		{"down", func(in *PlanInput) { in.Action, in.RollbackIfSupported = ActionDown, true }},
		{"teardown", func(in *PlanInput) { in.Action = ActionTeardown }},
		{"teardown with its data", func(in *PlanInput) { in.Action, in.DeleteData = ActionTeardown, true }},
		{"job", func(in *PlanInput) { in.Action, in.Job, in.RetryJob = ActionJob, "backup", true }},
		{"recover", func(in *PlanInput) { in.Action, in.Recover, in.Source = ActionRecover, RecoverCurrent, Source{} }},
		{"go back", func(in *PlanInput) { in.GoBack, in.RollbackIfSupported = earlier, true }},
		{"restore", func(in *PlanInput) { in.Restore, in.RollbackIfSupported = restore, true }},
		{"go back with a restore", func(in *PlanInput) { in.GoBack, in.Restore = earlier, map[string]string{"db": "s2"} }},
		{"accept", func(in *PlanInput) { in.AcceptData, in.SkipSnapshots = []string{"db"}, []string{"db"} }},
		{"accept of a service that ran", func(in *PlanInput) { in.AcceptData = []string{"web"} }},
	} {
		f := newFake()
		f.deploy = &agentapi.DeployInfo{Api: DeployAPI, Actions: []string{"up", "start", "stop", "restart", "down", "teardown", "job", "recover"},
			PinnedImages: true, Snapshots: true, Restore: true, SnapshotRemoval: true, DeleteVolumes: true}
		f.copies = []*agentapi.Snapshot{{SnapshotId: "copy", Stack: "web", Digest: "files"}}
		f.saved = []*agentapi.DataSnapshot{{Id: "s1", Service: "db", State: "saved", ImageId: "sha256:then"},
			{Id: "s2", Service: "db", State: "expired", ImageId: "sha256:then", RequestId: earlier}}
		s, in := setup(t, f)
		if err := os.WriteFile(filepath.Join(s.Store.dir, ".digest-key"), make([]byte, 32), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.Store.Save(&Record{RequestID: earlier, Stack: "web", Host: "h1", EngineID: "docker:one", CreatedAt: savedAt, SentAt: &savedAt,
			State: StateRecorded, Outcome: OutcomeSucceeded, Source: "git", Revision: "c0ffee", SnapshotID: "copy", ArchiveDigest: "files",
			Request: encode(&agentapi.DeployRequest{Recipe: &agentapi.DeployRecipe{SnapshotId: "copy", Entrypoint: "old.pkl"}}),
			Plan: encode(&agentapi.DeployPlan{Images: &agentapi.PlanImages{Items: []*agentapi.PlannedImage{
				{Reference: "db:1", Services: []string{"db"}}, {Reference: "job:1", Id: "sha256:job", Jobs: []string{"backup"}}}}}),
			Result: encode(&agentapi.DeployResult{Resources: []*agentapi.ResourceResult{
				{Resource: &agentapi.DeployResource{Kind: "container", Name: "web-db", Service: "db"}, State: "done", ImageId: "sha256:ran"}}})}); err != nil {
			t.Fatal(err)
		}
		if err := s.Store.saveNoted("web", Noted{At: savedAt, Host: "h1", Items: []Unknown{{Service: "db"}, {Service: "web", ServiceCreated: true}}}); err != nil {
			t.Fatal(err)
		}
		tc.ask(&in)
		rec, err := s.Plan(t.Context(), in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		rec.RequestID, rec.CreatedAt, rec.UpdatedAt, rec.ReadAt = "", time.Time{}, time.Time{}, time.Time{}
		line, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s, %d plans: %s\n", tc.name, len(f.planReqs), line)
	}
	golden(t, "plans.txt", out.Bytes())
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if want, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Errorf("not what %s has, %v:\n%s", path, err, got)
	}
}
