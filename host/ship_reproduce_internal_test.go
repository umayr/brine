package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
	"github.com/umayr/dill/internal/orchestrator"
)

// A bind that moves to a source the project fills is still refused when the old
// path holds what the shipment would not reproduce: data a container wrote beside
// the project's own files, or a project file it has rewritten. An identical copy
// of what is shipped passes.
func TestStrandedBindsRefuseDataTheShipmentWouldNotReproduce(t *testing.T) {
	keyed := func(stack, rel, plain string) string { return stack + "|" + rel + "|" + plain }
	sum := func(rel, content string) string {
		h := sha256.Sum256([]byte(content))
		return keyed("app", rel, hex.EncodeToString(h[:]))
	}
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, test := range map[string]struct {
		source  string            // the bind source, relative to BindRoot
		project map[string]string // the shipped files, by path in BindRoot
		old     map[string]string // what the old path holds, by path inside it
		link    bool              // also a link in the old path
		left    string            // the entry named; empty when the move is allowed
	}{
		"a placeholder and data": {"data", map[string]string{"data/.gitkeep": ""}, map[string]string{".gitkeep": "", "base/PG_VERSION": "16"}, false, "base/PG_VERSION"},
		"a rewritten file":       {"acme.json", map[string]string{"acme.json": "{}"}, map[string]string{"": `{"certs":[1]}`}, false, "acme.json"},
		"an unchanged file":      {"nginx.conf", map[string]string{"nginx.conf": "server {}"}, map[string]string{"": "server {}"}, false, ""},
		"an identical folder":    {"conf", map[string]string{"conf/a": "1", "conf/sub/b": "2"}, map[string]string{"a": "1", "sub/b": "2"}, false, ""},
		"a changed file in it":   {"conf", map[string]string{"conf/a": "1"}, map[string]string{"a": "changed"}, false, "a"},
		"a link in it":           {"conf", map[string]string{"conf/a": "1"}, map[string]string{"a": "1"}, true, "link"},
		"less than is shipped":   {"conf", map[string]string{"conf/a": "1", "conf/b": "2"}, map[string]string{"a": "1"}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bindRoot, oldRoot := filepath.Join(dir, "bind"), filepath.Join(dir, "old")
			p := &shipPlan{keyed: keyed, stack: "app", bindRoot: bindRoot, holds: map[string]bool{filepath.Join(bindRoot, test.source): true}}
			for rel, content := range test.project {
				p.files = append(p.files, shipFile{rel: rel, sum: sum(rel, content)})
			}
			had := filepath.Join(oldRoot, test.source)
			for rel, content := range test.old {
				if rel == "" {
					write(t, had, content)
				} else {
					write(t, filepath.Join(had, rel), content)
				}
			}
			if test.link {
				if err := os.Symlink("a", filepath.Join(had, "link")); err != nil {
					t.Fatal(err)
				}
			}
			mount, _ := json.Marshal(map[string]any{"type": "bind", "source": filepath.Join(bindRoot, test.source), "target": "/data"})
			cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Mounts: []json.RawMessage{mount}}}}
			live := []liveState{{Name: "app_web", Live: &orchestrator.LiveConfig{Volumes: []config.VolumeMount{{Type: "bind", Source: had, Target: "/data"}}}}}
			err := strandedBinds(cfg, "app", live, nil, p.reproduces)
			var failure *Error
			refused := errors.As(err, &failure)
			if refused != (test.left != "") {
				t.Fatalf("refused = %v: %v", refused, err)
			}
			if !refused {
				return
			}
			if failure.Reason != ReasonInvalidConfig || !strings.Contains(failure.Detail, "move the data first") ||
				!strings.Contains(failure.Detail, had) || !strings.Contains(failure.Detail, test.left) {
				t.Errorf("%s: %s", failure.Reason, failure.Detail)
			}
			for _, content := range test.old {
				if len(content) > 4 && strings.Contains(failure.Detail, content) {
					t.Errorf("content of the old path is in %q", failure.Detail)
				}
			}
		})
	}
}

// An old path that is missing or an empty folder is not refused, shipped or not.
func TestStrandedBindsAllowAnEmptyOldPathWhenShipped(t *testing.T) {
	dir := t.TempDir()
	bindRoot, empty := filepath.Join(dir, "bind"), filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &shipPlan{keyed: func(_, _, plain string) string { return plain }, stack: "app", bindRoot: bindRoot, holds: map[string]bool{filepath.Join(bindRoot, "data"): true},
		files: []shipFile{{rel: "data/seed", sum: "x"}}}
	mount, _ := json.Marshal(map[string]any{"type": "bind", "source": filepath.Join(bindRoot, "data"), "target": "/data"})
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Mounts: []json.RawMessage{mount}}}}
	for _, had := range []string{empty, filepath.Join(dir, "missing")} {
		live := []liveState{{Name: "app_web", Live: &orchestrator.LiveConfig{Volumes: []config.VolumeMount{{Type: "bind", Source: had, Target: "/data"}}}}}
		if err := strandedBinds(cfg, "app", live, nil, p.reproduces); err != nil {
			t.Errorf("%s: %v", had, err)
		}
	}
}
