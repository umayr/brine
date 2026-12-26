package webhooks

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// v0400 is a database as Brine v0.40.0 left it when it stopped in the middle of
// its work, with every table in use. Its key is 32 bytes of 1.
//
//go:embed testdata/v0.40.0.sql
var v0400 string

func TestDatabaseOfV0400IsReadAndWrittenAlike(t *testing.T) {
	t.Parallel()
	ctx, dir := context.Background(), filepath.Join(t.TempDir(), "private")
	os.Mkdir(dir, 0700)
	for _, name := range []string{"webhooks.lock", "webhooks.db"} {
		os.WriteFile(filepath.Join(dir, name), nil, 0600)
	}
	db, e := sql.Open("sqlite", filepath.Join(dir, "webhooks.db"))
	if e == nil {
		_, e = db.Exec("BEGIN;" + v0400 + "COMMIT")
	}
	if e != nil {
		t.Fatal(e)
	}
	db.Close()
	now := time.Date(2026, 12, 20, 9, 8, 0, 0, time.UTC)
	s := openService(t, Config{Directory: dir, Now: func() time.Time { return now }})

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
		if e != nil {
			t.Fatal(e)
		}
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
	if want := map[string]string{
		"hook rejected":     "stack_busy",
		"hook unknown":      "",
		"backup completed":  "",
		"updates completed": "",
		"sent running":      "",
		"lost unknown":      "restart_requires_inspection",
		"changed cancelled": "trigger_changed",
		"nightly accepted":  "run_step",
	}; e != nil || len(all) != len(want) || !maps.Equal(got, want) {
		t.Errorf("requests: %v %v", got, e)
	}
	if d, e := s.AlertDestinations(ctx); e != nil || len(d) != 1 || d[0].Broken || d[0].Waiting != 3 {
		t.Errorf("alert destinations: %+v %v", d, e)
	}
	if r, e := s.StackReliability(ctx, "st_media"); e != nil || r.Tries != 5 {
		t.Errorf("reliability: %+v %v", r, e)
	}
	if held, e := s.UpdateRule(ctx, "st_media"); e != nil || held == nil || *held.WaitDays != 3 {
		t.Errorf("update rule: %+v %v", held, e)
	}
	var kind string
	if e := s.db.QueryRow("SELECT json_extract(CAST(terminal AS TEXT),'$.type') FROM lifecycle_records WHERE id='op_open'").Scan(&kind); e != nil || kind != "operation.outcome_unknown" {
		t.Errorf("open operation: %s %v", kind, e)
	}
	// Its keys open: a delivery is signed and an alert is sent.
	f := receive(t, s)
	now = now.Add(time.Hour)
	for range 4 {
		if _, e := s.sendDue(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if len(f.got) == 0 || f.got[0].host != "ntfy.example.com" {
		t.Errorf("sent: %+v", f.got)
	}
}
