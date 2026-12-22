//go:build linux || darwin

package prepared

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func privateDir(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPreparedStoreReopensImmutableRecord(t *testing.T) {
	p, r := privateDir(t), fixtureRecord(t)
	s, err := OpenStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if other, e := OpenStore(p); e == nil {
		other.Close()
		t.Fatal("opened competing writer")
	}
	id, err := s.Publish(r, r.IssuedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := s.Publish(r, r.IssuedAt); e == nil {
		t.Fatal("duplicate was published")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.Read(id, r.IssuedAt.Add(time.Second))
	if err != nil || got.JournalID != r.JournalID || got.Update.Replacements[0] != r.Update.Replacements[0] {
		t.Fatal("failed exact reopen", err)
	}
	if _, e := s.Read(id, r.ExpiresAt); !errors.Is(e, ErrRecord) {
		t.Fatal("expired candidate remained usable")
	}
	if _, e := os.Stat(filepath.Join(p, filename(id))); e != nil {
		t.Fatal("expiry deleted evidence", e)
	}
	if err := os.Rename(p, p+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	if _, e := s.Read(id, r.IssuedAt); !errors.Is(e, ErrStore) {
		t.Fatal("replaced root did not fail closed")
	}
}

func TestPreparedStoreListsUnexpiredOnlyWhenEveryRecordReads(t *testing.T) {
	p, r := privateDir(t), fixtureRecord(t)
	s, err := OpenStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.Publish(r, r.IssuedAt)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Unexpired(r.IssuedAt); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if got, err := s.Unexpired(r.ExpiresAt); err != nil || len(got) != 0 {
		t.Fatal("listed an expired candidate", got, err)
	}
	// Even after expiry, a record that cannot be read is not "none".
	if err := os.WriteFile(filepath.Join(p, filename(id)), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Unexpired(r.ExpiresAt); err == nil {
		t.Fatal("listed past a tampered record")
	}
}

func TestPreparedStoreRefusesInterruptedOrUntrustedState(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, string) string{
		"pending": func(t *testing.T, p string) string {
			if err := os.WriteFile(filepath.Join(p, pendingName), []byte("incomplete"), 0600); err != nil {
				t.Fatal(err)
			}
			return p
		},
		"world readable": func(t *testing.T, p string) string {
			if err := os.Chmod(p, 0755); err != nil {
				t.Fatal(err)
			}
			return p
		},
		"missing": func(t *testing.T, p string) string { return filepath.Join(p, "missing") },
		"symlink": func(t *testing.T, p string) string {
			if err := os.Symlink(p, p+"-link"); err != nil {
				t.Fatal(err)
			}
			return p + "-link"
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := setup(t, privateDir(t))
			if s, e := OpenStore(p); !errors.Is(e, ErrStore) {
				if s != nil {
					s.Close()
				}
				t.Fatal("unsafe store opened", e)
			}
			if name == "pending" {
				if _, e := os.Stat(filepath.Join(p, pendingName)); e != nil {
					t.Fatal("pending evidence removed")
				}
			}
		})
	}
}

func TestPreparedStoreRejectsTamperAndCapacity(t *testing.T) {
	r := fixtureRecord(t)
	p := privateDir(t)
	s, err := OpenStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id, err := s.Publish(r, r.IssuedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, filename(id)), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, e := s.Read(id, r.IssuedAt); !errors.Is(e, ErrStore) {
		t.Fatal("tampered record was read")
	}
	p = privateDir(t)
	for i := 0; i < maxStoredRecords; i++ {
		item := r
		item.PriorRequestID = fmt.Sprintf("%032x", i+1)
		body, digest, e := EncodeRecord(item)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(p, filename(digest)), body, 0600); e != nil {
			t.Fatal(e)
		}
	}
	full, err := OpenStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	if _, e := full.Publish(r, r.IssuedAt); !errors.Is(e, ErrCapacity) {
		t.Fatal("full store did not refuse publish", e)
	}
	entries, e := os.ReadDir(p)
	if e != nil || len(entries) != maxStoredRecords {
		t.Fatal("capacity refusal changed records")
	}
}
