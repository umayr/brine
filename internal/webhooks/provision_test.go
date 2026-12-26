package webhooks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

func TestExistingStorageNeverSilentlyReinitializes(t *testing.T) {
	t.Parallel()
	cfg := Config{Directory: filepath.Join(t.TempDir(), "state")}
	if s, e := OpenExisting(cfg); e == nil {
		s.Close()
		t.Fatal("uninitialized state opened")
	}
	testutil.OK(t, Provision(cfg.Directory))
	key, e := LoadKey(filepath.Join(cfg.Directory, KeyFile))
	if e != nil {
		t.Fatal(e)
	}
	cfg.EncryptionKey = key
	testutil.OK(t, Provision(cfg.Directory))
	if again, e := LoadKey(filepath.Join(cfg.Directory, KeyFile)); e != nil || !bytes.Equal(again, key) {
		t.Fatal("provisioning replaced the key", e)
	}
	cfg.EncryptionKey = bytes.Clone(key)
	s, e := OpenExisting(cfg)
	if e != nil {
		t.Fatal(e)
	}
	testEndpoint(t, s)
	s.Close()
	os.Remove(filepath.Join(cfg.Directory, "webhooks.db"))
	os.Remove(filepath.Join(cfg.Directory, "webhooks.db-wal"))
	os.Remove(filepath.Join(cfg.Directory, "webhooks.db-shm"))
	if reopened, e := Open(cfg); e == nil {
		reopened.Close()
		t.Fatal("missing database silently reinitialized")
	}
	if reopened, e := OpenExisting(cfg); e == nil {
		reopened.Close()
		t.Fatal("lost state presented as empty")
	}
}
func TestIncomingReceiptPreservesImmutableBinding(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	r, e := acceptRequest(s, tr, key, `{"id":"immutable-binding"}`, &testDispatcher{})
	if e != nil {
		t.Fatal(e)
	}
	if r.Binding.StackID != tr.StackID || r.Binding.TargetID != tr.TargetID || r.Binding.Action != tr.Action {
		t.Fatal("binding absent from receipt")
	}
	s.DeleteTrigger(context.Background(), tr.ID, tr.Version)
	records, _ := s.Requests(context.Background(), tr.ID)
	if records[0].Binding.StackID != tr.StackID || records[0].Binding.TargetID != tr.TargetID {
		t.Fatal("retired binding lost")
	}
}
