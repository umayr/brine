package webhooks

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
)

// The log says why the storage failed. Whoever asked learns only that it did,
// and neither is told a saved value, which can be a secret.
func TestStorageFailureIsLoggedWithoutValues(t *testing.T) {
	s := testService(t, 10)
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	fails := func(want string) {
		t.Helper()
		logged.Reset()
		for range 2 {
			if _, e := s.Endpoints(context.Background()); e != errStorage {
				t.Fatalf("answered %v", e)
			}
		}
		if out := logged.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, want) || strings.Contains(out, "synthetic") {
			t.Fatalf("logged %q, want once %q", out, want)
		}
		clear(failures.logged)
	}
	for _, config := range []string{`{"created_at":"synthetic-token"}`, `synthetic-token`} {
		if _, e := s.db.Exec("INSERT OR REPLACE INTO endpoints(id,config,secret) VALUES('wh_1',?,'synthetic-key')", config); e != nil {
			t.Fatal(e)
		}
		fails(errDamaged.Error())
	}
	if _, e := s.db.Exec("DROP TABLE endpoints"); e != nil {
		t.Fatal(e)
	}
	fails("no such table: endpoints")
}
