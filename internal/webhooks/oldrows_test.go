package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// A database may hold triggers of the action "backup". None is listed, run or
// counted, and each stays as it is.
func TestBackupRowsAreNoTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := Config{Directory: filepath.Join(t.TempDir(), "private")}
	s := openService(t, cfg)
	old := map[string]string{}
	for i := range maxTriggers {
		id := fmt.Sprint("wh_old", i)
		// Those past the first are turned off; one that is not still never runs.
		config, err := json.Marshal(map[string]any{"id": id, "name": "Backup", "stack_id": fmt.Sprint("stack", i), "target_id": "local",
			"action": "backup", "job": "backup", "max_age_hours": 26, "enabled": i == 0, "no_end_date": true, "version": 1,
			"schedule": map[string]string{"at": "03:00", "zone": "UTC"}})
		testutil.OK(t, err)
		_, err = s.db.Exec("INSERT INTO triggers(id,config,secret) VALUES(?,?,?)", id, config, []byte{})
		testutil.OK(t, err)
		old[id] = string(config)
	}
	testutil.OK(t, s.Close())
	s = openService(t, cfg)
	now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	if all, err := s.Triggers(ctx); err != nil || len(all) != 0 {
		t.Fatalf("listed: %+v %v", all, err)
	}
	// The limit is for the others alone.
	first := dailyTrigger(t, s, "stack0", "03:00")
	for i := 1; i < maxTriggers; i++ {
		dailyTrigger(t, s, fmt.Sprint("stack", i), "03:00")
	}
	if all, err := s.Triggers(ctx); err != nil || len(all) != maxTriggers {
		t.Fatalf("%d listed, %v", len(all), err)
	}
	*now = now.Add(time.Hour)
	queueDue(t, s)
	var queued, others int
	testutil.OK(t, s.db.QueryRow("SELECT COUNT(*), COUNT(*) FILTER (WHERE trigger_id LIKE 'wh_old%') FROM incoming_requests").Scan(&queued, &others))
	if queued != maxTriggers || others != 0 {
		t.Fatalf("%d queued, %d of them old rows", queued, others)
	}
	if got := newest(t, s, first.ID); got.Status != StatusAccepted {
		t.Fatalf("%+v", got)
	}
	for id, config := range old {
		var got string
		if err := s.db.QueryRow("SELECT CAST(config AS TEXT) FROM triggers WHERE id=?", id).Scan(&got); err != nil || got != config {
			t.Fatal(id, got, err)
		}
	}
}
