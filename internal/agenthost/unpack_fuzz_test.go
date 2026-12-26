package agenthost

import (
	"archive/tar"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whatever an archive holds, nothing is written beside the folder it is
// unpacked into, and no link in an accepted one leads out of it.
func FuzzUnpack(f *testing.F) {
	for _, headers := range [][]tar.Header{
		{{Name: "compose.pkl", Typeflag: tar.TypeReg, Size: 3, Mode: 0o644}},
		{{Name: "a/", Typeflag: tar.TypeDir, Mode: 0o500}, {Name: "a/b", Typeflag: tar.TypeReg, Size: 3}, {Name: "l", Typeflag: tar.TypeSymlink, Linkname: "a/b"}},
		{{Name: "../out", Typeflag: tar.TypeReg, Size: 3}},
		{{Name: "up", Typeflag: tar.TypeSymlink, Linkname: ".."}, {Name: "up/out", Typeflag: tar.TypeReg, Size: 3}},
		{{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "."}, {Name: "l", Typeflag: tar.TypeSymlink, Linkname: "d/../x"}},
		{{Name: "f", Typeflag: tar.TypeFifo}},
	} {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		for _, h := range headers {
			if err := w.WriteHeader(&h); err != nil {
				f.Fatal(err)
			}
			if h.Size > 0 {
				_, _ = w.Write([]byte(strings.Repeat("x", int(h.Size))))
			}
		}
		_ = w.Close()
		f.Add(b.Bytes())
	}
	f.Fuzz(func(t *testing.T, archive []byte) {
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		if err := os.Mkdir(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		// Folders may come out read-only, which would keep them from removal.
		t.Cleanup(func() {
			_ = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					_ = os.Chmod(p, 0o700)
				}
				return nil
			})
		})
		_, _, _, err := unpack(bytes.NewReader(archive), dest)
		if beside, readErr := os.ReadDir(parent); readErr != nil || len(beside) != 1 {
			t.Fatalf("something was written beside the folder: %v %v", beside, readErr)
		}
		if err != nil {
			return
		}
		real, err := filepath.EvalSymlinks(dest)
		if err != nil {
			t.Fatal(err)
		}
		if err := filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&fs.ModeSymlink == 0 {
				return err
			}
			to, err := filepath.EvalSymlinks(p)
			if err != nil || to != real && !strings.HasPrefix(to, real+string(filepath.Separator)) {
				t.Errorf("accepted link %s leads to %q: %v", p, to, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
