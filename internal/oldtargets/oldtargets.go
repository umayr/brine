// Package oldtargets lists the HTTPS targets an earlier Brine paired, so that
// they can be re-paired with Brine's own agent. Brine no longer uses them.
//
// The registry file holds each target's pairing, a bearer credential. Only the
// IDs are decoded: no field of this package can hold a credential or an
// address, so neither is kept, logged or shown. The file is never written.
package oldtargets

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// Target is one entry of the old registry.
type Target struct {
	ID string
	// HTTPS is false for an entry a still older release wrote for SSH.
	HTTPS bool
}

// ErrUnreadable means the list could not be read; it is not an empty list.
var ErrUnreadable = errors.New("Brine could not read the old HTTPS targets list")

const maxFile = 4 << 20

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// set records whether a JSON string is non-empty without keeping it.
type set bool

func (s *set) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = v != ""
	return nil
}

// List reads dir's targets.json. A missing file is no list at all: (nil, nil).
func List(dir string) ([]Target, error) {
	// Non-blocking, so a FIFO in its place cannot hang startup; only a regular
	// file is read.
	f, err := os.OpenFile(filepath.Join(dir, "targets.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrUnreadable
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, ErrUnreadable
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(raw) > maxFile {
		return nil, ErrUnreadable
	}
	return decode(raw)
}

func decode(raw []byte) ([]Target, error) {
	var file struct {
		Targets []struct {
			ID    string `json:"id"`
			HTTPS set    `json:"https_address"`
		} `json:"targets"`
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&file); err != nil || file.Targets == nil {
		return nil, ErrUnreadable
	}
	out := make([]Target, 0, len(file.Targets))
	seen := map[string]bool{}
	for _, t := range file.Targets {
		if !validID.MatchString(t.ID) || seen[t.ID] {
			return nil, ErrUnreadable
		}
		seen[t.ID] = true
		out = append(out, Target{ID: t.ID, HTTPS: bool(t.HTTPS)})
	}
	return out, nil
}
