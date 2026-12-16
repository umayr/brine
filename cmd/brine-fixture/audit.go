package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/audit"
)

// seedFixtureAudit opens a disposable audit log holding synthetic entries.
// state is "" or "ok" (a normal log), "near-full" (over 90% of a small limit)
// or "unavailable" (a damaged file). Nothing here touches a real log.
func seedFixtureAudit(dir, state string) (*audit.Store, error) {
	auditDir := filepath.Join(dir, "audit")
	max := audit.DefaultMaxBytes
	if state == "near-full" {
		max = audit.MinMaxBytes
	}
	store := audit.Open(auditDir, max)
	now := time.Now()
	rows := []audit.Entry{
		{Actor: "admin", Via: "cookie", Action: "stack.deploy", Object: "homepage", Result: audit.ResultAccepted, Status: 200, Remote: "192.0.2.10", RequestID: "req-0001"},
		{Actor: "admin", Via: "cookie", Action: "stack.file.write", Object: "homepage/compose.pkl", Result: audit.ResultAccepted, Status: 200, Remote: "192.0.2.10"},
		{Actor: "admin", Via: "cookie", Action: "stack.restore.confirm", Object: "media", Result: audit.ResultInvalid, Status: 409, Remote: "192.0.2.10"},
		{Actor: "ci", Via: "bearer", Action: "stack.restart", Object: "media", Result: audit.ResultAccepted, Status: 200, Remote: "192.0.2.44"},
		{Actor: "ci", Via: "bearer", Action: "stack.teardown", Object: "media", Result: audit.ResultError, Status: 500, Remote: "192.0.2.44"},
		{Actor: "admin", Via: "cookie", Action: "variables.update", Result: audit.ResultRefused, Status: 403, Remote: "192.0.2.10"},
		{Actor: audit.Anonymous, Action: "auth.login", Result: audit.ResultRefused, Status: 401, Remote: "198.51.100.23"},
		{Actor: "admin", Via: "cookie", Action: "image.pull", Result: audit.ResultAccepted, Status: 200, Remote: "192.0.2.10"},
	}
	switch state {
	case "unavailable":
		if err := os.MkdirAll(auditDir, 0o700); err != nil {
			return nil, err
		}
		return store, os.WriteFile(store.Path(), []byte("synthetic damaged audit file\n"), 0o600)
	case "near-full":
		for i := 0; store.Status().State != audit.StateNearFull; i++ {
			e := rows[i%len(rows)]
			e.Time = now.Add(-time.Duration(i) * time.Minute)
			store.Record(e)
			if i > 5000 {
				return nil, fmt.Errorf("audit fixture never reached the warning level")
			}
		}
		return store, nil
	}
	for i, e := range rows {
		e.Time = now.Add(-time.Duration(len(rows)-i) * 7 * time.Minute)
		store.Record(e)
	}
	return store, nil
}
