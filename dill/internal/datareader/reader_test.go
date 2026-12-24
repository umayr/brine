//go:build linux || darwin

package datareader

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// volume is a folder with something of each kind, beside a file that is not in it.
func volume(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "volume")
	outside := filepath.Join(dir, "outside")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "a", "deep"), 0o755))
	must(os.Mkdir(outside, 0o755))
	must(os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0o600))
	must(os.WriteFile(filepath.Join(root, "a", "one"), []byte("one\n"), 0o640))
	must(os.WriteFile(filepath.Join(root, "a", "odd\nname"), []byte("odd"), 0o644))
	must(os.Symlink("one", filepath.Join(root, "a", "near")))
	must(os.Symlink("../../outside/secret", filepath.Join(root, "a", "out")))
	must(os.Symlink(outside, filepath.Join(root, "absolute")))
	must(os.Symlink("a", filepath.Join(root, "inside")))
	must(syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644))
	f, err := os.Create(filepath.Join(root, "holes"))
	must(err)
	must(f.Truncate(1 << 20))
	_, err = f.WriteAt([]byte("end"), 1<<20-3)
	must(errors.Join(err, f.Close()))
	return root
}

// exec runs a command as the helper does.
func exec(root string, command []string) (stdout []byte, code int) {
	var out bytes.Buffer
	code = Main(root, command[2:], &out, io.Discard)
	return out.Bytes(), code
}

func listed(t *testing.T, root, path string) Listing {
	t.Helper()
	out, code := exec(root, ListCommand(path))
	if code != 0 {
		t.Fatalf("list %q: code %d", path, code)
	}
	var l Listing
	if err := json.Unmarshal(out, &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func fetched(t *testing.T, root, path string, limit uint64) (Entry, []byte, int) {
	t.Helper()
	out, code := exec(root, ReadCommand(path, "name", limit))
	line, content, _ := bytes.Cut(out, []byte("\n"))
	var e Entry
	if len(line) > 0 {
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
	}
	return e, content, code
}

func TestListing(t *testing.T) {
	root := volume(t)
	var got []string
	for _, e := range listed(t, root, "").Entries {
		got = append(got, fmt.Sprintf("%s %s %d %s", e.Name, e.Kind, e.Size, filepath.Base(string(e.Target))))
	}
	if want := []string{"a folder 0 .", "absolute link 0 outside", "holes file 1048576 .", "inside link 0 a", "pipe pipe 0 ."}; !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	inner := listed(t, root, "a").Entries
	if i := slices.IndexFunc(inner, func(e Entry) bool { return string(e.Name) == "odd\nname" }); i < 0 {
		t.Errorf("a name with a newline is missing: %v", inner)
	}
}

func TestListingIsBounded(t *testing.T) {
	root := t.TempDir()
	for i := range MaxEntries + 500 {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := listed(t, root, "")
	if !l.More || len(l.Entries) != MaxEntries || string(l.Entries[0].Name) != "00000" || string(l.Entries[MaxEntries-1].Name) != "00999" {
		t.Fatal(l.More, len(l.Entries))
	}
}

// Nothing outside is reached, whichever way a path asks for it.
func TestPathsStayInside(t *testing.T) {
	root := volume(t)
	for path, want := range map[string]*Refusal{
		"..":                   ErrPath,
		"../outside/secret":    ErrPath,
		"a/../../outside":      ErrPath,
		"/etc/passwd":          ErrPath,
		"a//one":               ErrPath,
		"a/./one":              ErrPath,
		"a/":                   ErrPath,
		"a\x00/one":            ErrPath,
		"absolute":             ErrLink,
		"absolute/secret":      ErrLink,
		"a/out":                ErrLink,
		"a/near":               ErrLink, // also to a file inside
		"inside":               ErrLink,
		"inside/one":           ErrLink,
		"a/one/more":           ErrSpecial,
		"pipe":                 ErrSpecial,
		"missing":              ErrNotFound,
		"a/missing/further/in": ErrNotFound,
	} {
		if out, code := exec(root, ReadCommand(path, "x", 1<<30)); code != want.Code || len(out) != 0 {
			t.Errorf("read %q: code %d with %d bytes, want %d (%s)", path, code, len(out), want.Code, want)
		}
		if out, code := exec(root, ListCommand(path)); code == 0 || len(out) != 0 {
			t.Errorf("list %q: code %d with %d bytes", path, code, len(out))
		}
	}
	for _, args := range [][]string{nil, {"list"}, {"list", "a"}, {"read", "=", "=", "-"}, {"write", "="}} {
		if out, code := exec(root, append([]string{"dill", Command}, args...)); code == 0 || len(out) != 0 {
			t.Errorf("%q: code %d with %d bytes", args, code, len(out))
		}
	}
}

func TestFile(t *testing.T) {
	root := volume(t)
	e, content, code := fetched(t, root, "a/one", 4)
	if code != 0 || e.Kind != File || string(e.Name) != "name" || e.Size != 4 || string(content) != "one\n" {
		t.Error(e, content, code)
	}
	if _, content, code = fetched(t, root, "a/odd\nname", 100); code != 0 || string(content) != "odd" {
		t.Error("a name with a newline:", content, code)
	}
	if e, content, code = fetched(t, root, "holes", 1<<20); code != 0 || e.Size != 1<<20 || len(content) != 1<<20 || !strings.HasSuffix(string(content), "\x00end") {
		t.Error("a file with holes:", e, len(content), code)
	}
	if out, code := exec(root, ReadCommand("a/one", "x", 3)); code != ErrTooLarge.Code || len(out) != 0 {
		t.Error("over the limit:", out, code)
	}
}

func TestShorterFileIsAnError(t *testing.T) {
	var out bytes.Buffer
	if err := whole(&out, strings.NewReader("abc"), 4); !errors.Is(err, ErrChanged) {
		t.Error(err)
	}
	if err := whole(&out, strings.NewReader("abcdef"), 4); err != nil {
		t.Error("a file that grows:", err)
	}
}

func TestFolder(t *testing.T) {
	root := volume(t)
	if err := os.Chtimes(filepath.Join(root, "a", "one"), time.Unix(1, 0), time.Unix(-5, 0)); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" { // others refuse the name
		if err := os.WriteFile(filepath.Join(root, "not\xfftext"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e, content, code := fetched(t, root, "", 1<<30)
	if code != 0 || e.Kind != Folder {
		t.Fatal(e, code)
	}
	got := map[string]string{}
	in := tar.NewReader(bytes.NewReader(content))
	for {
		h, err := in.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(in)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = fmt.Sprintf("%c %d %s", h.Typeflag, len(data), filepath.Base(h.Linkname))
		if h.Name == "name/a/one" && (h.Mode != 0o640 || h.ModTime.Unix() != -5 || string(data) != "one\n") {
			t.Error(h, data)
		}
	}
	want := map[string]string{"name/": "5 0 .", "name/a/": "5 0 .", "name/a/deep/": "5 0 .", "name/a/one": "0 4 .", "name/a/odd\nname": "0 3 .",
		"name/a/near": "2 0 one", "name/a/out": "2 0 secret", "name/absolute": "2 0 outside", "name/inside": "2 0 a", "name/holes": "0 1048576 .", "name/pipe": "6 0 ."}
	if runtime.GOOS == "linux" {
		want["name/not\xfftext"] = "0 1 ."
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if _, _, code := fetched(t, root, "", 1<<20); code != ErrTooLarge.Code {
		t.Error("over the limit:", code)
	}
}

// A folder or file that is swapped for a link again and again is either read as
// it was or refused, and what the link points at is never read.
func TestSwappedLink(t *testing.T) {
	root := volume(t)
	outside := filepath.Join(filepath.Dir(root), "outside")
	if err := errors.Join(os.Mkdir(filepath.Join(root, "real"), 0o755), os.WriteFile(filepath.Join(root, "real", "secret"), []byte("inside!"), 0o600),
		os.Symlink(outside, filepath.Join(root, "link"))); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		at := func(name string) string { return filepath.Join(root, name) }
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Rename(at("real"), at("swapped"))
			_ = os.Rename(at("swapped"), at("real"))
			_ = os.Rename(at("link"), at("swapped"))
			_ = os.Rename(at("swapped"), at("link"))
		}
	}()
	defer func() { close(stop); <-stopped }()
	read := 0
	for range 3000 {
		if _, content, code := fetched(t, root, "swapped/secret", 100); code == 0 {
			if string(content) != "inside!" {
				t.Fatalf("read %q through a link", content)
			}
			read++
		} else if RefusalOf(int64(code)) == nil {
			t.Fatal("code", code)
		}
		if out, _ := exec(root, ReadCommand("swapped", "x", 1<<20)); bytes.Contains(out, []byte("outside\x00")) {
			t.Fatal("archived what a link points at")
		}
	}
	t.Log("read", read, "times")
}
