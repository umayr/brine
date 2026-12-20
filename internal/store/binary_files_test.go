package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func everyByte() []byte {
	b := make([]byte, 256)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

// A plain file of a workspace stack may hold any bytes: they are kept exactly,
// listed, read for a deploy and removed like any other kept file, and the rules
// for names, links, limits and Pkl are the same as for text.
func TestWorkspaceStackKeepsBinaryFiles(t *testing.T) {
	st, folder := newBoundStore(t)
	data := everyByte()
	if err := st.WriteFileBytes("web", "certs/server.p12", data); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(folder, "certs", "server.p12")); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("on disk: %d bytes, %v", len(got), err)
	}
	if got, err := st.ReadFileBytes("web", "certs/server.p12"); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read: %d bytes, %v", len(got), err)
	}
	if got, err := st.ReadSourceFile("web", "certs/server.p12"); err != nil || got != string(data) {
		t.Fatalf("read for a deploy: %d bytes, %v", len(got), err)
	}
	if files, _ := st.Files("web"); !slices.Contains(files, "certs/server.p12") {
		t.Fatalf("not listed: %v", files)
	}
	if files, _ := st.SourceFiles("web"); !slices.Contains(files, "certs/server.p12") {
		t.Fatalf("not listed for a deploy: %v", files)
	}
	if !store.IsBinary(data) || store.IsBinary([]byte("plain\n")) || !store.IsBinary([]byte("a\x00b")) || !store.IsBinary([]byte{0xff}) {
		t.Fatal("IsBinary")
	}

	// Text writes still refuse bytes that are not text, so the editor cannot
	// damage a binary file by saving it.
	if err := st.WriteFile("web", "certs/server.p12", string(data)); err == nil || !strings.Contains(err.Error(), "not text") {
		t.Fatalf("text save of binary: %v", err)
	}
	if got, _ := st.ReadFileBytes("web", "certs/server.p12"); !bytes.Equal(got, data) {
		t.Fatal("the file changed")
	}

	// Replace keeps the name; the same rules as text apply to a name.
	if err := st.WriteFileBytes("web", "certs/server.p12", []byte{0, 1}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"compose.pkl", "x.pkl", "meta.json", "../x.bin", "/x.bin", "a/../b.bin", ".env", "a//b.bin"} {
		if err := st.WriteFileBytes("web", name, data); err == nil {
			t.Errorf("%s was kept", name)
		}
	}
	if err := st.WriteFileBytes("web", "big.bin", make([]byte, store.MaxFileBytes+1)); err == nil {
		t.Error("a file over the limit was kept")
	}
	if err := st.WriteFileBytes("web", "ok.bin", make([]byte, store.MaxFileBytes-4)); err != nil {
		t.Errorf("a file at the limit: %v", err)
	}
	if err := st.DeleteFile("web", "ok.bin"); err != nil {
		t.Fatal(err)
	}

	// A link where the file is, or in its folder, is never followed.
	outside := filepath.Join(t.TempDir(), "secret.bin")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "link.bin")); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteFileBytes("web", "link.bin", data); err == nil {
		t.Error("wrote through a link")
	}
	if got, _ := os.ReadFile(outside); string(got) != "secret" {
		t.Fatalf("the file outside changed: %q", got)
	}

	if err := st.DeleteFile("web", "certs/server.p12"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadFileBytes("web", "certs/server.p12"); err == nil {
		t.Error("read after delete")
	}
}
