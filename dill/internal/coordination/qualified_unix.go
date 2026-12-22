//go:build linux || darwin

package coordination

import (
	"context"
	"errors"

	"github.com/umayr/brine/dill/internal/stacklock"
)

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
