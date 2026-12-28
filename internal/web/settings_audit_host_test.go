package web

import (
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/audit"
)

// The filter takes a host's name as well as its ID. A name that no host has
// finds nothing.
func TestAuditPageFiltersByHostName(t *testing.T) {
	t.Parallel()
	rig := newHostsRig(t, true)
	rig.handler.ownName.first("nas")
	rig.handler.fleet = rig.handler.hosts.newHostsAccess(listedDirectory{{ID: "h1", Name: "media"}}, &fakePairing{})
	store := audit.Open(t.TempDir(), 1<<20)
	for object, host := range map[string]string{"on-own": audit.LocalHost, "on-paired": "h1", "on-removed": "h9"} {
		store.Record(audit.Entry{Time: time.Now(), Actor: "admin", Action: "container.stop", Object: object, Host: host, Result: audit.ResultAccepted, Status: 200})
	}
	rig.handler.Audit = store

	for filter, want := range map[string]string{
		"media": "on-paired", "MEDIA": "on-paired", "%20media%20": "on-paired", "h1": "on-paired",
		"nas": "on-own", "local": "on-own", "h9": "on-removed", "attic": "",
	} {
		w := rig.do("GET", "/settings/audit?q="+filter, hostsBearer(), nil)
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatalf("%q: %d", filter, w.Code)
		}
		for _, object := range []string{"on-own", "on-paired", "on-removed"} {
			if got := strings.Contains(body, "<bdi data-audit-subject>"+object+"</bdi>"); got != (object == want) {
				t.Errorf("filter %q: %s listed %v", filter, object, got)
			}
		}
		if want == "" && !strings.Contains(body, "No entries match") {
			t.Errorf("filter %q does not say that nothing matches", filter)
		}
	}
}
