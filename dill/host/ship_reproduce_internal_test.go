package host

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A bind that moves to a source the project fills is still refused when the old
// path holds what the shipment would not reproduce: data a container wrote beside
// the project's own files, or a project file it has rewritten. An identical copy
// of what is shipped passes.
func TestStrandedBindsRefuseDataTheShipmentWouldNotReproduce(t *testing.T) {
	t.Parallel()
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
		landed  map[string]string // what an Apply that failed left in the new source
		left    string            // the entry named; empty when the move is allowed
	}{
		"a placeholder and data": {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{".gitkeep": "", "base/PG_VERSION": "16"}, left: "base/PG_VERSION"},
		"a rewritten file":       {source: "acme.json", project: map[string]string{"acme.json": "{}"}, old: map[string]string{"": `{"certs":[1]}`}, left: "acme.json"},
		"an unchanged file":      {source: "nginx.conf", project: map[string]string{"nginx.conf": "server {}"}, old: map[string]string{"": "server {}"}},
		"an identical folder":    {source: "conf", project: map[string]string{"conf/a": "1", "conf/sub/b": "2"}, old: map[string]string{"a": "1", "sub/b": "2"}},
		"a changed file in it":   {source: "conf", project: map[string]string{"conf/a": "1"}, old: map[string]string{"a": "changed"}, left: "a"},
		"a link in it":           {source: "conf", project: map[string]string{"conf/a": "1"}, old: map[string]string{"a": "1"}, link: true, left: "link"},
		"less than is shipped":   {source: "conf", project: map[string]string{"conf/a": "1", "conf/b": "2"}, old: map[string]string{"a": "1"}},
		// An Apply that shipped the placeholder and then failed leaves it in the
		// new source, which is no longer empty.
		"a failed apply left the placeholder": {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{".gitkeep": "", "base/PG_VERSION": "16"}, landed: map[string]string{".gitkeep": ""}, left: "base/PG_VERSION"},
		"a failed apply and nothing more":     {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{".gitkeep": ""}, landed: map[string]string{".gitkeep": ""}},
		// What a person copied with cp -a, before the next plan.
		"a copy of the data":         {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{".gitkeep": "", "base/PG_VERSION": "16"}, landed: map[string]string{".gitkeep": "", "base/PG_VERSION": "16"}},
		"a copy that differs":        {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{"base/PG_VERSION": "16"}, landed: map[string]string{"base/PG_VERSION": "17"}, left: "base/PG_VERSION"},
		"a copy with a link":         {source: "data", project: map[string]string{"data/.gitkeep": ""}, old: map[string]string{"a": "1"}, link: true, landed: map[string]string{"a": "1", "link": "1"}, left: "link"},
		"a copy of a rewritten file": {source: "acme.json", project: map[string]string{"acme.json": "{}"}, old: map[string]string{"": `{"certs":[1]}`}, landed: map[string]string{"": `{"certs":[1]}`}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bindRoot, oldRoot := filepath.Join(dir, "bind"), filepath.Join(dir, "old")
			p := &shipPlan{keyed: keyed, stack: "app", bindRoot: bindRoot, holds: map[string]bool{filepath.Join(bindRoot, test.source): true}}
			for rel, content := range test.project {
				p.files = append(p.files, shipFile{rel: rel, size: int64(len(content)), sum: sum(rel, content)})
			}
			had := filepath.Join(oldRoot, test.source)
			for rel, content := range test.old {
				if rel == "" {
					write(t, had, content)
				} else {
					write(t, filepath.Join(had, rel), content)
				}
			}
			for rel, content := range test.landed {
				if rel == "" {
					write(t, filepath.Join(bindRoot, test.source), content)
				} else {
					write(t, filepath.Join(bindRoot, test.source, rel), content)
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
			if failure.Reason != ReasonDataLeftBehind || !strings.Contains(failure.Detail, "move the data first") ||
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
	t.Parallel()
	dir := t.TempDir()
	bindRoot, empty := filepath.Join(dir, "bind"), filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &shipPlan{keyed: func(_, _, plain string) string { return plain }, stack: "app", bindRoot: bindRoot, holds: map[string]bool{filepath.Join(bindRoot, "data"): true},
		files: []shipFile{{rel: "data/seed", size: 1, sum: "x"}}}
	mount, _ := json.Marshal(map[string]any{"type": "bind", "source": filepath.Join(bindRoot, "data"), "target": "/data"})
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Mounts: []json.RawMessage{mount}}}}
	for _, had := range []string{empty, filepath.Join(dir, "missing")} {
		live := []liveState{{Name: "app_web", Live: &orchestrator.LiveConfig{Volumes: []config.VolumeMount{{Type: "bind", Source: had, Target: "/data"}}}}}
		if err := strandedBinds(cfg, "app", live, nil, p.reproduces); err != nil {
			t.Errorf("%s: %v", had, err)
		}
	}
}

// What a container can put in its own old folder in place of a file, a pipe or a
// link to a device that never ends, is named and not read.
func TestStrandedBindsDoNotReadWhatIsNotAFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bindRoot, had := filepath.Join(dir, "bind"), filepath.Join(dir, "old")
	for _, d := range []string{filepath.Join(bindRoot, "data"), had} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bindRoot, "data", "a"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(had, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/zero", filepath.Join(had, "zero")); err != nil {
		t.Fatal(err)
	}
	p := &shipPlan{keyed: func(_, _, plain string) string { return plain }, stack: "app", bindRoot: bindRoot}
	done := make(chan string, 1)
	go func() { _, left := p.reproduces(filepath.Join(bindRoot, "data"), had); done <- left }()
	select {
	case left := <-done:
		if left != "pipe" && left != "zero" {
			t.Errorf("left %q", left)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it waited on a pipe or a device")
	}
}
