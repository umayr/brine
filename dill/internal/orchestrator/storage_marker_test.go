package orchestrator

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestCheckMarkers(t *testing.T) {
	entry := func(h tar.Header, body string) openArchive {
		return func(_ context.Context, _ config.VolumeMount, path string) (io.ReadCloser, error) {
			if path != "/data/.m" {
				t.Errorf("read %q", path)
			}
			var b bytes.Buffer
			w := tar.NewWriter(&b)
			if h.Name == "" {
				h.Name = ".m"
			}
			h.Size = int64(len(body))
			if err := w.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(body))
			_ = w.Close()
			return io.NopCloser(&b), nil
		}
	}
	fails := func(err error) openArchive {
		return func(context.Context, config.VolumeMount, string) (io.ReadCloser, error) { return nil, err }
	}
	volumes := []config.VolumeMount{
		{Type: "bind", Source: "/plain", Target: "/plain"}, // expects nothing, so is not read
		{Type: "bind", Source: "/mnt/nas", Target: "/data", Expect: &config.StorageMarker{ID: "nas", File: ".m"}},
	}
	for name, c := range map[string]struct {
		open openArchive
		want string
	}{
		"right":        {entry(tar.Header{Typeflag: tar.TypeReg}, "nas\n"), ""},
		"other":        {entry(tar.Header{Typeflag: tar.TypeReg}, "hunter2"), "another ID than nas"},
		"empty":        {entry(tar.Header{Typeflag: tar.TypeReg}, ""), "another ID than nas"},
		"longer":       {entry(tar.Header{Typeflag: tar.TypeReg}, "nas2"), "another ID than nas"},
		"large":        {entry(tar.Header{Typeflag: tar.TypeReg}, "nas"+strings.Repeat("\n", maxMarkerBytes)), "not a small regular file"},
		"link":         {entry(tar.Header{Typeflag: tar.TypeSymlink, Linkname: "/etc/x"}, ""), "not a small regular file"},
		"folder":       {entry(tar.Header{Typeflag: tar.TypeDir, Name: ".m/"}, ""), "not a small regular file"},
		"pipe":         {entry(tar.Header{Typeflag: tar.TypeFifo}, ""), "not a small regular file"},
		"another file": {entry(tar.Header{Typeflag: tar.TypeReg, Name: "x"}, "nas"), "not a small regular file"},
		"absent":       {fails(errNoMarker), "has no .m"},
		"not mounted":  {fails(errNotMounted), "mounted by no container"},
		"refused":      {fails(errors.New("permission denied")), "could not be read"},
		"no archive": {func(context.Context, config.VolumeMount, string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("")), nil
		}, "could not be read"},
	} {
		err := checkMarkers(context.Background(), "web", "s", volumes, c.open)
		if c.want == "" {
			if err != nil {
				t.Error(name, err)
			}
			continue
		}
		var storage *StorageError
		if !errors.As(err, &storage) || len(storage.Failures) != 1 || !strings.Contains(err.Error(), c.want) || storage.Failures[0].Source != "/mnt/nas" {
			t.Error(name, err)
		}
		// Any file can have the name, so what it holds is not shown.
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Error(name, "shows the content")
		}
	}
	// A cancelled request is not a failed check.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := checkMarkers(ctx, "web", "s", volumes, fails(context.Canceled)); !errors.Is(err, context.Canceled) || errors.As(err, new(*StorageError)) {
		t.Error(err)
	}
}
