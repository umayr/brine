//go:build linux || darwin

package host

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// filesHost is a host whose stack "app" has the volume app_data and the folder
// data/web, and mounts that are not to be opened.
func filesHost(t *testing.T) *moveHost {
	t.Helper()
	h := newMoveHost(t, "one")
	h.engine.folder = t.TempDir()
	for name, content := range map[string]string{
		filepath.Join(h.engine.folder, "in volume"): "volume",
		filepath.Join(h.bind, "data/web/index"):     "folder",
		filepath.Join(h.bind, "data/other/private"): "not mounted",
		filepath.Join(h.bind, "config"):             "a file",
	} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("other", filepath.Join(h.bind, "data", "linked")); err != nil {
		t.Fatal(err)
	}
	h.engine.add("app_data", nil)
	h.engine.add("remote", nil)
	h.engine.volumes["remote"].Options = map[string]string{"type": "none", "o": "bind", "device": "/etc"}
	h.engine.add("elsewhere", nil)
	unnamed := strings.Repeat("ab", 32)
	h.engine.add(unnamed, nil)
	mount := func(kind, source, target string) config.VolumeMount {
		return config.VolumeMount{Type: kind, Source: source, Target: target}
	}
	h.engine.stack = []string{"app-web-1", "app-db-1"}
	h.engine.live = map[string]*orchestrator.LiveConfig{
		"app-web-1": {SystemLabels: map[string]string{"dill.service": "web"}, Volumes: []config.VolumeMount{
			mount("volume", "app_data", "/srv"), mount("bind", filepath.Join(h.bind, "data/web"), "/www"), mount("bind", filepath.Join(h.bind, "config"), "/config"),
			mount("bind", filepath.Join(h.bind, "data/linked"), "/linked"), mount("bind", "/var/run/docker.sock", "/docker.sock"), mount("bind", "/etc", "/host-etc"),
			mount("bind", h.bind+"-neighbour", "/neighbour"), mount("tmpfs", "", "/tmp"), mount("volume", "remote", "/remote")}},
		"app-db-1": {SystemLabels: map[string]string{"dill.service": "db"}, Volumes: []config.VolumeMount{mount("volume", "app_data", "/data"), mount("volume", unnamed, "/scratch")},
			AnonymousVolumes: []config.VolumeMount{mount("volume", unnamed, "/scratch")}},
	}
	return h
}

func (h *moveHost) ref(kind ResourceKind, name, path string) FileRef {
	return FileRef{Stack: "app", BindRoot: h.bind, Kind: kind, Name: name, Path: path}
}

func (h *moveHost) readFile(t *testing.T, ref FileRef, limit uint64) (content string, e FileEntry, err error) {
	t.Helper()
	var out bytes.Buffer
	err = h.ReadFile(t.Context(), ref, limit, func(got FileEntry) error { e = got; return nil }, &out)
	return out.String(), e, err
}

func TestFilePlaces(t *testing.T) {
	t.Parallel()
	h := filesHost(t)
	places, err := h.FilePlaces(t.Context(), "app", h.bind)
	if err != nil {
		t.Fatal(reasonText(err))
	}
	var got []string
	for _, p := range places {
		line := string(p.Kind) + " " + p.Name[:min(len(p.Name), 11)]
		for _, m := range p.Mounts {
			line += " " + m.Service + ":" + m.Target
		}
		if p.Unnamed {
			line += " unnamed"
		}
		if p.Closed != "" {
			line += " closed"
		}
		got = append(got, line)
	}
	want := []string{"volume abababababa db:/scratch unnamed", "volume app_data db:/data web:/srv", "volume remote web:/remote closed",
		"folder data/linked web:/linked closed", "folder data/web web:/www"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// Without the stack's own folder nothing says which folders are its data.
	if places, err := h.FilePlaces(t.Context(), "app", ""); err != nil || slices.ContainsFunc(places, func(p FilePlace) bool { return p.Kind == Folder }) {
		t.Error(places, err)
	}
}

func TestFilesOfPlaces(t *testing.T) {
	t.Parallel()
	h := filesHost(t)
	entries, more, err := h.ListFiles(t.Context(), h.ref(Volume, "app_data", ""))
	if err != nil || more || len(entries) != 1 || entries[0].Name != "in volume" || entries[0].Size != 6 || time.Since(entries[0].Modified) > time.Hour {
		t.Fatal(entries, more, reasonText(err))
	}
	s := h.engine.spec
	if m := s.Mounts[0]; !m.ReadOnly || m.Volume != "app_data" || s.Memory == 0 || s.Processes == 0 || !slices.Equal(s.CapAdd, []string{"DAC_READ_SEARCH"}) || s.Name != helperName("app") {
		t.Errorf("%+v", s)
	}
	if content, e, err := h.readFile(t, h.ref(Folder, "data/web", "index"), 6); err != nil || content != "folder" || e.Name != "index" || e.Size != 6 {
		t.Error(content, e, reasonText(err))
	}
	if m := h.engine.spec.Mounts[0]; m.Folder != h.bind || !m.ReadOnly {
		t.Errorf("a folder is reached from the stack's own: %+v", m)
	}
	content, e, err := h.readFile(t, h.ref(Folder, "data/web", ""), 1<<20)
	if err != nil || e.Kind != FileKindFolder || e.Name != "web" || !strings.Contains(content, "web/index") {
		t.Error(e, reasonText(err))
	}
	_, _, err = h.readFile(t, h.ref(Folder, "data/web", "index"), 5)
	wantReason(t, "over the limit", err, ReasonFileRefused)
	_, _, err = h.readFile(t, h.ref(Folder, "data/web", "gone"), 5)
	wantReason(t, "a missing file", err, ReasonNotFound)
}

func TestFilesNotMountedAreRefused(t *testing.T) {
	t.Parallel()
	h := filesHost(t)
	h.engine.spec = orchestrator.HelperSpec{}
	for name, c := range map[string]struct {
		ref  FileRef
		want Reason
	}{
		"a volume of another stack":     {h.ref(Volume, "elsewhere", ""), ReasonNotFound},
		"a volume that is a folder":     {h.ref(Volume, "remote", ""), ReasonFileRefused},
		"a folder that is not mounted":  {h.ref(Folder, "data/other", ""), ReasonNotFound},
		"the folder above":              {h.ref(Folder, "data", "other/private"), ReasonNotFound},
		"the stack's whole folder":      {h.ref(Folder, ".", ""), ReasonNotFound},
		"a folder outside":              {h.ref(Folder, "/etc", ""), ReasonNotFound},
		"a folder outside, by parents":  {h.ref(Folder, "../../etc", ""), ReasonNotFound},
		"a folder behind a link":        {h.ref(Folder, "data/linked", ""), ReasonFileRefused},
		"a single file":                 {h.ref(Folder, "config", ""), ReasonNotFound},
		"a way out of a folder":         {h.ref(Folder, "data/web", "../other/private"), ReasonInvalidRequest},
		"a way out of a volume":         {h.ref(Volume, "app_data", "../../etc"), ReasonInvalidRequest},
		"an absolute path":              {h.ref(Volume, "app_data", "/etc/passwd"), ReasonInvalidRequest},
		"a kind that is not a place":    {h.ref(Container, "app-web-1", ""), ReasonNotFound},
		"no stack":                      {FileRef{Stack: "", Kind: Volume, Name: "app_data"}, ReasonInvalidRequest},
		"a folder without the root set": {FileRef{Stack: "app", Kind: Folder, Name: "data/web"}, ReasonNotFound},
	} {
		_, _, err := h.ListFiles(t.Context(), c.ref)
		wantReason(t, "list "+name, err, c.want)
		_, _, err = h.readFile(t, c.ref, 1<<20)
		wantReason(t, "read "+name, err, c.want)
	}
	if h.engine.spec.Name != "" {
		t.Error("a helper ran:", h.engine.spec)
	}
}

// A read holds the lock of a move's copies, which then wait, and gives up when
// nobody takes what it reads.
func TestFilesTakeTurnsAndStall(t *testing.T) {
	h := filesHost(t)
	err := h.ReadFile(t.Context(), h.ref(Volume, "app_data", "in volume"), 100, func(FileEntry) error {
		_, _, err := h.ListFiles(t.Context(), h.ref(Volume, "app_data", ""))
		wantReason(t, "a second read", err, ReasonStackBusy)
		return nil
	}, io.Discard)
	if err != nil {
		t.Fatal(reasonText(err))
	}
	was := filesStall
	filesStall = 50 * time.Millisecond
	blocked := make(chan struct{})
	t.Cleanup(func() { filesStall = was; close(blocked) })
	err = h.ReadFile(t.Context(), h.ref(Volume, "app_data", "in volume"), 100, func(FileEntry) error { return nil },
		writerFunc(func([]byte) (int, error) { <-blocked; return 0, io.ErrClosedPipe }))
	wantReason(t, "a reader nobody listens to", err, ReasonReadFailed)
}
