package server

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

func journalEvents(t *testing.T, s *Server) []webhooks.Event {
	t.Helper()
	db, e := sql.Open("sqlite", filepath.Join(s.Config.WebhooksDir(), "webhooks.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	rows, e := db.Query("SELECT terminal FROM lifecycle_records ORDER BY id")
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	out := []webhooks.Event{}
	for rows.Next() {
		var b []byte
		var event webhooks.Event
		if rows.Scan(&b) != nil || json.Unmarshal(b, &event) != nil {
			t.Fatal("incomplete operation journal")
		}
		out = append(out, event)
	}
	return out
}
