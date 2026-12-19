// Package legacybroker keeps Brine's record of stacks migrated off the retired
// secret broker. A stack the broker registered stays protected until its
// registration is recorded here; the broker's own state is never written.
package legacybroker

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const fileName = "broker-migrated.json"

// Record is one completed migration or removal.
type Record struct {
	Stack    string    `json:"stack"`
	Actor    string    `json:"actor"`
	At       time.Time `json:"at"`
	Secrets  int       `json:"secrets"`
	Bindings []string  `json:"bindings,omitempty"`
	// Removed is set when the stack was removed instead of migrated.
	Removed bool `json:"removed,omitempty"`
}

type document struct {
	Registrations map[string]Record `json:"registrations"`
}

// Records is the migration store. A missing file means nothing is migrated;
// a file that cannot be read means the same, so protection stays.
type Records struct {
	mu   sync.Mutex
	path string
}

// Open returns the store under dataDir.
func Open(dataDir string) *Records { return &Records{path: filepath.Join(dataDir, fileName)} }

func (r *Records) read() (document, error) {
	d := document{Registrations: map[string]Record{}}
	raw, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return document{}, err
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return document{}, err
	}
	if d.Registrations == nil {
		d.Registrations = map[string]Record{}
	}
	return d, nil
}

// Migrated reports whether the registration was migrated. Any doubt is false.
func (r *Records) Migrated(registration string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	d, err := r.read()
	if err != nil {
		return false
	}
	_, ok := d.Registrations[registration]
	return ok
}

// Save records the registrations as migrated.
func (r *Records) Save(registrations []string, rec Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, err := r.read()
	if err != nil {
		return err
	}
	for _, id := range registrations {
		d.Registrations[id] = rec
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.path), fileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), r.path)
}
