package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// A database with every subject in use, left in the middle of its work, is read
// and written alike when it is opened again.
func TestExistingDatabaseIsReadAndWrittenAlike(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	local := Resource{ID: "local", Name: "Local", Kind: "docker"}
	media := Resource{ID: "st_media", Name: "media", Kind: "stack"}

	subscribe(t, s, "operation.completed", "stack.broken", "stack.updated", "container.state_changed")
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/topic"})
	publish(t, s, deployEvent("evt_1", "failed", ""))

	// One request is running and another waits.
	for _, name := range []string{"lost", "waiting"} {
		tr, key, e := s.SaveTrigger(ctx, Trigger{Name: name, StackID: "st_" + name, TargetID: "local", Action: "restart", Enabled: true})
		testutil.OK(t, e)
		_, e = acceptRequest(s, tr, key, `{"id":"release-1"}`, &testDispatcher{})
		testutil.OK(t, e)
		if name == "lost" {
			_, e = s.with(nil).claimIncoming(ctx)
			testutil.OK(t, e)
		}
	}

	three := 3
	updates := rule(media.ID)
	updates.WaitDays = &three
	saveRule(t, s, updates)
	open, e := s.BeginOperation(ctx, testEvent("op_open"))
	testutil.OK(t, e)
	testutil.OK(t, open.Started(ctx))
	_, e = s.BeginMetadataMutation(ctx, media.ID, media.ID, "", "write", []Event{{Type: "stack.updated", Stack: media, Target: local}})
	testutil.OK(t, e)
	running := "running"
	base := Event{Type: "container.state_changed", Stack: media, Target: local, Container: &Resource{ID: "web"}}
	testutil.OK(t, s.observeOne(ctx, "container:web", base, Observation{Availability: "reported", Value: &running}))
	broken := AppSample{Stack: media, Broken: map[string]string{"web": "crashed"}}
	testutil.OK(t, s.WatchApps(ctx, local, []AppSample{broken}))
	*now = now.Add(brokenAfter)
	testutil.OK(t, s.WatchApps(ctx, local, []AppSample{broken}))
	testutil.OK(t, s.SetStackReliability(ctx, media.ID, StackReliability{Tries: 5}))
	testutil.OK(t, s.KeepApp(ctx, media, local, KeptApp{Starts: 2, At: *now}, "", "", nil))
	testutil.OK(t, s.Close())

	s = openService(t, s.cfg)
	now = clock(s, *now)

	// What is read is written again byte by byte.
	for query, into := range map[string]func() any{
		"SELECT config FROM endpoints":          func() any { return new(Endpoint) },
		"SELECT payload FROM events":            func() any { return new(Event) },
		"SELECT config FROM triggers":           func() any { return new(Trigger) },
		"SELECT binding FROM incoming_requests": func() any { return new(Trigger) },
		"SELECT record FROM incoming_requests":  func() any { return new(IncomingRequest) },
		"SELECT base FROM lifecycle_records":    func() any { return new(Event) },
		"SELECT events FROM metadata_mutations": func() any { return new([]Event) },
		"SELECT value FROM observations":        func() any { return new(Observation) },
		"SELECT config FROM alert_destinations": func() any { return new(alertConfig) },
		"SELECT body FROM alert_items":          func() any { return new(alertItem) },
		"SELECT value FROM broken_apps":         func() any { return new(brokenApp) },
		"SELECT value FROM kept_apps":           func() any { return new(KeptApp) },
	} {
		rows, e := s.db.Query(query)
		testutil.OK(t, e)
		n := 0
		for ; rows.Next(); n++ {
			var stored []byte
			v := into()
			if e := rows.Scan(&stored); e != nil || json.Unmarshal(stored, v) != nil || !bytes.Equal(marshal(v), stored) {
				t.Errorf("%s: %s is written as %s", query, stored, marshal(v))
			}
		}
		if rows.Close(); n == 0 {
			t.Errorf("%s: nothing", query)
		}
	}

	all, e := s.Requests(ctx, "")
	got := map[string]string{}
	for _, r := range all {
		got[r.Binding.Name+" "+string(r.Status)] = r.Reason
	}
	if e != nil || len(got) != 2 || got["lost unknown"] != "restart_requires_inspection" || got["waiting accepted"] != "" {
		t.Errorf("requests: %v %v", got, e)
	}
	if d, e := s.AlertDestinations(ctx); e != nil || len(d) != 1 || d[0].Broken || d[0].Waiting == 0 {
		t.Errorf("alert destinations: %+v %v", d, e)
	}
	if r, e := s.StackReliability(ctx, media.ID); e != nil || r.Tries != 5 {
		t.Errorf("reliability: %+v %v", r, e)
	}
	if held, e := s.UpdateRule(ctx, media.ID); e != nil || held == nil || *held.WaitDays != 3 {
		t.Errorf("update rule: %+v %v", held, e)
	}
	var kind string
	if e := s.db.QueryRow("SELECT json_extract(CAST(terminal AS TEXT),'$.type') FROM lifecycle_records WHERE id='op_open'").Scan(&kind); e != nil || kind != "operation.outcome_unknown" {
		t.Errorf("open operation: %s %v", kind, e)
	}
	// Its keys open: a delivery is signed and an alert is sent.
	f := receive(t, s)
	*now = now.Add(time.Hour)
	s.now = func() time.Time { return *now }
	for range 4 {
		_, e := s.sendDue(ctx)
		testutil.OK(t, e)
		_, e = s.sendOne(ctx)
		testutil.OK(t, e)
	}
	signed, alerted := false, false
	for _, r := range f.got {
		signed = signed || r.host == "hooks.example.com"
		alerted = alerted || r.host == "ntfy.example.com"
	}
	if !signed || !alerted {
		t.Errorf("sent: %+v", f.got)
	}
}
