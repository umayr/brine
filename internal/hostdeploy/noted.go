package hostdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// The host keeps what a restore left unknown under the stack's name, so it can
// name data that no record Brine has explains: a restore by a deleted stack of
// this name, or one whose records are gone. Brine keeps the host's last answer
// beside the records, to show it and to offer the ways on.

// Noted is what a host last said is unknown of a stack's data.
type Noted struct {
	At    time.Time `json:"at"`
	Host  string    `json:"host"`
	Items []Unknown `json:"items"`
}

// notedName starts with a dot, which List passes over.
const notedName = ".data-unknown"

// Noted reads the host's last answer for a stack; the zero value when it said
// nothing is unknown.
func (s *Store) Noted(stack string) (Noted, error) {
	var out Noted
	dir, err := s.stackDir(stack)
	if err != nil {
		return out, err
	}
	data, err := os.ReadFile(filepath.Join(dir, notedName))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		return Noted{}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	return out, nil
}

func (s *Store) saveNoted(stack string, n Noted) error {
	dir, err := s.stackDir(stack)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, notedName)
	if len(n.Items) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// With adds to unknown, which the records gave, what the host named and the
// records do not. born leaves out what was noted for a deleted stack of this
// name. A success recorded since clears a service, as it does in the records.
func (n Noted) With(unknown []Unknown, records []*Record, host string, born time.Time) []Unknown {
	if n.Host != host || n.At.Before(born) {
		return unknown
	}
	for _, item := range n.Items {
		known := slices.ContainsFunc(unknown, func(u Unknown) bool { return u.Service == item.Service })
		cleared := slices.ContainsFunc(records, func(r *Record) bool {
			if r.Host != host || !r.CreatedAt.After(n.At) || r.Outcome != OutcomeSucceeded {
				return false
			}
			return IsDeploy(r.ActionName()) && len(r.Services()) == 0 || r.Restores()[item.Service] != "" || slices.Contains(r.Accepts(), item.Service)
		})
		if !known && !cleared {
			// Nothing here says that its command has ended.
			item.MayBeWriting, item.FromHost = true, true
			unknown = append(unknown, item)
		}
	}
	slices.SortStableFunc(unknown, func(a, b Unknown) int {
		switch {
		case a.Service < b.Service:
			return -1
		case a.Service > b.Service:
			return 1
		}
		return 0
	})
	return unknown
}

func unknownOf(items []*agentapi.UnknownData) []Unknown {
	out := []Unknown{}
	for _, u := range items {
		out = append(out, Unknown{Service: u.GetService(), SnapshotID: u.GetSnapshotId(), RequestID: u.GetRequestId(), Restored: u.GetRestored(), ServiceCreated: u.GetServiceCreated()})
	}
	return out
}

// note keeps what the host just said is unknown of a stack's data. whole says
// that the answer covers the stack, so what it leaves out is no longer unknown;
// otherwise it names only what one request met. A failure to keep it changes no
// request: the host refuses again, and says it again.
func (s *Service) note(ctx context.Context, c agentapi.HostServiceClient, stack, host string, items []Unknown, whole bool) {
	old, err := s.Store.Noted(stack)
	if err != nil || old.Host != host {
		old = Noted{}
	}
	if !whole {
		if len(items) == 0 {
			return
		}
		for _, u := range old.Items {
			if !slices.ContainsFunc(items, func(i Unknown) bool { return i.Service == u.Service }) {
				items = append(items, u)
			}
		}
	}
	if len(items) == 0 && len(old.Items) == 0 {
		return
	}
	// The safety copy of the restore the host names is a way on too.
	if len(items) > 0 {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), volumesTimeout)
		defer cancel()
		list, err := listSnapshots(ctx, c, stack)
		if err != nil {
			log.Printf("host deploy: stack %q: the safety copy was not read: %v", stack, err)
		}
		for i, u := range items {
			items[i].SafetyUnread = err != nil && u.RequestID != ""
			for _, x := range list {
				if u.RequestID != "" && x.GetKind() == "safety" && x.GetService() == u.Service && x.GetRequestId() == u.RequestID {
					items[i].SafetyID = x.GetId()
				}
			}
		}
	}
	if err := s.Store.saveNoted(stack, Noted{At: s.Store.now().UTC(), Host: host, Items: items}); err != nil {
		log.Printf("host deploy: stack %q: what the host said is unknown was not kept: %v", stack, err)
	}
}
