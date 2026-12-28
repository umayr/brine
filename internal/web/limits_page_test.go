package web

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

// The limits are an owner's to set, and reach the plans of deploys.
func TestLimitSettings(t *testing.T) {
	t.Parallel()
	r := rollbackRig(t, "paired")
	dir := t.TempDir()
	store := &hostdeploy.LimitStore{Dir: dir}
	r.handler.Deploys.Requests.Limits = store
	const at = "/settings/limits"
	form := url.Values{"memory_percent": {"25"}, "processes": {"500"}, "log_size": {"10"}, "log_files": {"3"}, "free_disk": {"4"}}

	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for who, headers := range map[string]map[string]string{"signed out": nil, "token": hostsBearer(), "no CSRF": noCSRF} {
		if w := r.do("POST", at, headers, form); w.Code < 300 {
			t.Errorf("%s: %d", who, w.Code)
		}
	}
	for name, value := range map[string]string{"memory_percent": "96", "processes": "-1", "log_size": "", "free_disk": "", "log_files": "many"} {
		bad := url.Values{}
		for k, v := range form {
			bad[k] = v
		}
		bad.Set(name, value)
		if w := r.post(at, bad); !strings.Contains(w.Body.String(), "Nothing was changed") {
			t.Errorf("%s %q: %s", name, value, w.Body.String())
		}
	}
	if got, err := store.For(""); err != nil || got != (hostdeploy.Limits{FreeDiskGiB: 2}) {
		t.Fatalf("a refused request saved %+v: %v", got, err)
	}

	r.plan(url.Values{"action": {"up"}})
	if sent := r.lastPlanned(); sent.GetDefaults() != nil || sent.GetMinFreeDisk() != 2<<30 {
		t.Errorf("with no default on: %v", sent)
	}
	if w := r.post(at, form); !strings.Contains(w.Body.String(), "Saved") {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	r.plan(url.Values{"action": {"up"}})
	sent := r.lastPlanned()
	if d := sent.GetDefaults(); d.GetMemoryPercent() != 25 || d.GetPidsLimit() != 500 || d.GetLogMaxSize() != 10<<20 || d.GetLogMaxFile() != 3 || sent.GetMinFreeDisk() != 4<<30 {
		t.Errorf("a deploy asks %v", sent)
	}
	if body := r.do("GET", "/settings/reliability", r.session, nil).Body.String(); !strings.Contains(body, `value="500"`) {
		t.Errorf("page: %s", body)
	}

	// A file that cannot be read is not taken for no limits.
	if err := os.WriteFile(filepath.Join(dir, hostdeploy.LimitSettingsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := r.lastPlanned()
	if body := r.plan(url.Values{"action": {"up"}}); !strings.Contains(body, "Limits.json is damaged") || r.lastPlanned() != before && r.lastPlanned().GetDefaults() == nil {
		t.Errorf("a plan without the limits: %s", body)
	}
}
