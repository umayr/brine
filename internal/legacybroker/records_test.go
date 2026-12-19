package legacybroker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordsMigratedOnlyAfterSave(t *testing.T) {
	dir := t.TempDir()
	r := Open(dir)
	id := strings.Repeat("a", 32)
	if r.Migrated(id) {
		t.Fatal("nothing is migrated before a save")
	}
	if err := r.Save([]string{id}, Record{Stack: "demo", Actor: "admin", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if !r.Migrated(id) || r.Migrated(strings.Repeat("b", 32)) {
		t.Fatal("only the saved registration is migrated")
	}
	info, err := os.Stat(filepath.Join(dir, fileName))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("record file is not private: %v %v", info, err)
	}
	if !Open(dir).Migrated(id) {
		t.Fatal("record did not persist")
	}
}

func TestRecordsUnreadableMeansNotMigrated(t *testing.T) {
	dir := t.TempDir()
	r := Open(dir)
	id := strings.Repeat("a", 32)
	if err := r.Save([]string{id}, Record{Stack: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if r.Migrated(id) {
		t.Fatal("an unreadable record counted as migrated")
	}
	if r.Save([]string{id}, Record{Stack: "demo"}) == nil {
		t.Fatal("a save over an unreadable record must fail, not replace it")
	}
	var none *Records
	if none.Migrated(id) {
		t.Fatal("no store means nothing migrated")
	}
}
