package agentclient

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Only produce a *new*, disposable, canonical fixture. Existing operation rows,
// including unresolved requests, keep their identities. Never edit the live ledger.
func makeCapacityFixture(t *testing.T, source []byte, destDir string) {
	t.Helper()
	var journal struct {
		Version    int               `json:"version"`
		Target     string            `json:"target"`
		Operations []json.RawMessage `json:"operations"`
		JournalID  string            `json:"journalId"`
	}
	if err := json.Unmarshal(source, &journal); err != nil {
		t.Fatal(err)
	}
	if journal.Version < 2 || len(journal.Operations) == 0 || journal.JournalID == "" {
		t.Fatal("unexpected fixture journal")
	}
	const row = `{"requestId":"%032x","stack":"capacity-fixture","state":"not-admitted","effects":"none","mode":"fence"}`
	size := len(source)
	stride := len(fmt.Sprintf(row, 10000)) + 1
	for i := 10000; size+stride < (16<<20)-500; i++ {
		journal.Operations = append(journal.Operations, json.RawMessage(fmt.Sprintf(row, i)))
		size += stride
	}
	encoded, err := json.Marshal(journal)
	if err != nil || len(encoded) != size {
		t.Fatal("fixture canonical size mismatch")
	}
	f, err := os.OpenFile(filepath.Join(destDir, "operations.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(encoded); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}
