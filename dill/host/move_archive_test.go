package host

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
	"time"
)

// moveArchive is a small archive as the reader makes them. change alters it.
func moveArchive(t *testing.T, change func(name string, h *tar.Header, content []byte)) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	when := time.Unix(1700000000, 123456789)
	add := func(h tar.Header, content []byte) {
		h.Format, h.ModTime, h.Uid, h.Gid = tar.FormatPAX, when, 999, 1001
		h.Size = int64(len(content))
		if change != nil {
			content = bytes.Clone(content)
			change(h.Name, &h, content)
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	holed := make([]byte, 5*moveBlock)
	copy(holed[2*moveBlock:], "data")
	add(tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755}, nil)
	add(tar.Header{Name: "./a", Typeflag: tar.TypeReg, Mode: 0o600, PAXRecords: map[string]string{"SCHILY.xattr.user.k": "v"}}, []byte("content"))
	add(tar.Header{Name: "./b", Typeflag: tar.TypeLink, Linkname: "./a", Mode: 0o600}, nil)
	add(tar.Header{Name: "./c", Typeflag: tar.TypeSymlink, Linkname: "a", Mode: 0o777}, nil)
	add(tar.Header{Name: "./d", Typeflag: tar.TypeReg, Mode: 0o644}, holed)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestArchiveSumSeesEveryDifference(t *testing.T) {
	t.Parallel()
	whole := moveArchive(t, nil)
	want, err := archiveSum(bytes.NewReader(whole))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := archiveSum(iotest.OneByteReader(io.MultiReader(bytes.NewReader(whole), bytes.NewReader(make([]byte, 4096))))); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the same content in other pieces: %x, %v", got, err)
	}
	for name, change := range map[string]func(string, *tar.Header, []byte){
		"owner":     func(n string, h *tar.Header, _ []byte) { h.Uid += map[string]int{"./a": 1}[n] },
		"group":     func(n string, h *tar.Header, _ []byte) { h.Gid += map[string]int{"./": 1}[n] },
		"mode":      func(n string, h *tar.Header, _ []byte) { h.Mode |= map[string]int64{"./a": 0o4000}[n] },
		"time":      func(n string, h *tar.Header, _ []byte) { h.ModTime = h.ModTime.Add(1) },
		"link":      func(n string, h *tar.Header, _ []byte) { h.Linkname += map[string]string{"./c": "x"}[n] },
		"attribute": func(n string, h *tar.Header, _ []byte) { delete(h.PAXRecords, "SCHILY.xattr.user.k") },
		"content": func(n string, _ *tar.Header, c []byte) {
			if n == "./d" {
				c[len(c)-1] = 1
			}
		},
		"place of content": func(n string, _ *tar.Header, c []byte) {
			if n == "./d" {
				copy(c[moveBlock:], c[2*moveBlock:3*moveBlock])
				clear(c[2*moveBlock : 3*moveBlock])
			}
		},
	} {
		got, err := archiveSum(bytes.NewReader(moveArchive(t, change)))
		if err != nil || bytes.Equal(got, want) {
			t.Errorf("another %s: the same hash, or %v", name, err)
		}
	}
}

// However many bytes arrive, only a whole archive has a hash.
func TestArchiveSumRefusesACutArchive(t *testing.T) {
	t.Parallel()
	whole := moveArchive(t, nil)
	for n := range len(whole) {
		if sum, err := archiveSum(bytes.NewReader(whole[:n])); err == nil {
			t.Fatalf("%d of %d bytes have the hash %x", n, len(whole), sum)
		}
	}
	if _, err := archiveSum(bytes.NewReader(append(bytes.Clone(whole), 1))); err == nil {
		t.Fatal("bytes after the end were ignored")
	}
	broken := errors.New("broken")
	if _, err := archiveSum(io.MultiReader(bytes.NewReader(whole[:700]), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Fatalf("a failed read: %v", err)
	}
}

func TestArchiveSumRefusesDevices(t *testing.T) {
	t.Parallel()
	_, err := archiveSum(bytes.NewReader(moveArchive(t, func(n string, h *tar.Header, _ []byte) {
		if n == "./c" {
			h.Typeflag, h.Linkname = tar.TypeChar, ""
		}
	})))
	if err == nil {
		t.Fatal("a device was accepted")
	}
}
