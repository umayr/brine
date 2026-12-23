//go:build linux || darwin

package coordination

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/umayr/brine/dill/internal/stacklock"
)

// DockerIdentity is the journal's token for a Docker daemon, derived from the
// daemon ID.
func DockerIdentity(id string) (string, error) {
	if !safeDaemonID(id) {
		return "", errors.New("invalid qualified daemon identity")
	}
	sum := sha256.Sum256([]byte("dill-local-docker-v1\x00" + id))
	return hex.EncodeToString(sum[:]), nil
}

func safeDaemonID(s string) bool {
	if len(s) < 8 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

// HoldQualified takes, without waiting, the locks the qualified operation
// journal would take for a Docker daemon, a stack and the resources an
// operation touches, and refuses when any of them has an operation that needs
// inspection. It writes nothing. While the locks are held a qualified operation
// on the same stack or resources waits.
//
// daemonID is the Docker daemon's ID. ErrStackBusy means a qualified operation
// holds one of the locks, and a [*InspectionRequired] one that ended unresolved.
func (s *State) HoldQualified(ctx context.Context, daemonID, stack string, resources []ResourceInput) (unlock func(), err error) {
	target, err := DockerIdentity(daemonID)
	if err != nil {
		return nil, err
	}
	if _, err := s.scope(target, stack); err != nil {
		return nil, err
	}
	if err := ValidateInventory(resources); err != nil {
		return nil, err
	}
	record := Record{Target: target, Stack: s.token("stack", stack)}
	for _, r := range resources {
		record.Resources = append(record.Resources, Resource{r.Kind, s.token("resource:"+r.Kind, r.Name), r.Action})
	}
	var locks []*stacklock.Lock
	drop := func() { release(locks) }
	keys := keysFor(s, record)
	for i, key := range keys {
		if i > 0 && key == keys[i-1] {
			continue
		}
		lock, err := stacklock.TryAcquireAt(s.dir, key)
		if errors.Is(err, stacklock.ErrBusy) {
			drop()
			return nil, ErrStackBusy
		}
		if err != nil {
			drop()
			return nil, ErrRequestState
		}
		locks = append(locks, lock)
		old, err := s.load(nameFor(key), target, "")
		if err != nil {
			drop()
			return nil, err
		}
		if old != nil && needsInspection(*old) {
			drop()
			return nil, &InspectionRequired{old}
		}
	}
	if err := ctx.Err(); err != nil {
		drop()
		return nil, err
	}
	return drop, nil
}
