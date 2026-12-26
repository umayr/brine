//go:build linux || darwin

package coordination

// A finished request with nothing left to drop is retired: its record moves
// into one of 256 files of many, by the first byte of its ID. So the folder
// holds a bounded number of files however many requests there were, and none
// is ever forgotten.

import (
	"encoding/json"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// maxRetired bounds one file of retired records, some hundred thousand of them.
// Past it, records stay in files of their own.
const maxRetired = 64 << 20

func retiredName(id string) string { return "retired-" + id[:2] + ".json" }

func (s *State) readRetired(name string) (map[string]RequestRecord, error) {
	data, err := s.readFile(name, maxRetired)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]RequestRecord{}, nil
	}
	var records map[string]RequestRecord
	if err != nil || decodeRecords(data, &records) != nil || records == nil {
		return nil, ErrRequestState
	}
	return records, nil
}

// retire moves finished records into the files of many and removes their own
// files and locks. A record is written there before its own file goes, and
// readRequest looks in that order, so it is never missing. It is best effort:
// what fails is tried again after the next request.
func (s *State) retire(records []RequestRecord) {
	if len(records) == 0 {
		return
	}
	// Requests of other stacks finish meanwhile.
	lock, err := stacklock.TryAcquireAt(s.dir, s.lockKey("request-retired", ""))
	if err != nil {
		return
	}
	defer lock.Release()
	files := map[string][]RequestRecord{}
	for _, r := range records {
		name := retiredName(r.ID)
		files[name] = append(files[name], r)
	}
	for name, records := range files {
		all, err := s.readRetired(name)
		if err != nil {
			continue
		}
		for _, r := range records {
			all[r.ID] = r
		}
		data, err := json.Marshal(all)
		if err != nil || len(data) > maxRetired || s.replace(name, data) != nil {
			continue
		}
		for _, r := range records {
			_ = unix.Unlinkat(int(s.dir.Fd()), recordName(r.ID), 0)
			_ = stacklock.RemoveAt(s.dir, s.requestKey(r.ID))
		}
	}
}
