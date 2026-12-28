package fleet

import (
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
)

// Fresh is how old a reading may be and still be Known. An older one says only
// what was there then.
const Fresh = 10 * time.Minute

// State is what a Reading is good for.
type State int

const (
	// Unknown: there is no reading of the engine the host has now.
	Unknown State = iota
	// Known: read within Fresh, and no read has failed since.
	Known
	// OutOfDate: what was there when last read, which is older than Fresh or a
	// later read failed to renew.
	OutOfDate
)

// Failure says why a read of a host failed.
type Failure string

const (
	TimedOut   Failure = "timeout"
	EngineDown Failure = "unavailable" // the host's engine is not answering
	ReadFailed Failure = "failed"      // anything else
)

// FailureOf is why a read that gave err failed.
func FailureOf(err error) Failure {
	switch {
	case hostengine.TimedOut(err):
		return TimedOut
	case agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable:
		return EngineDown
	}
	return ReadFailed
}

// Reading is what is known of a host's containers, without asking the host.
type Reading struct {
	State State
	// Containers are nil when the State is Unknown, which says nothing of what
	// the host runs: it is not an empty host.
	Containers []engine.ContainerInfo
	At         time.Time // when Containers were read
	// Why is set when the newest read, made within Fresh, failed. The State is
	// then not Known.
	Why      Failure
	FailedAt time.Time
}

// lastRead is the last read that worked, by Brine's clock.
type lastRead struct {
	val     any
	at      time.Time
	changes uint64
	// engine is the host's engine ID when the read began, if Brine knew it.
	engine string
}

// readFailure is a read that failed after the last that worked, if any.
type readFailure struct {
	at  time.Time
	why Failure
}

// Containers is the newest reading of the host's containers, by whoever asked
// for it. It never asks the host.
func (f *Fleet) Containers(id string) Reading {
	key := flightKey(id, KindContainers)
	engineID := f.engineOf(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.Now()
	var out Reading
	if failed, ok := f.failed[key]; ok && now.Sub(failed.at) < Fresh {
		out.Why, out.FailedAt = failed.why, failed.at
	}
	last := f.lastOf(key, engineID)
	if last == nil {
		return out
	}
	out.Containers, out.At = last.val.([]engine.ContainerInfo), last.at
	out.State = OutOfDate
	if out.Why == "" && now.Sub(last.at) < Fresh {
		out.State = Known
	}
	return out
}

// Kept is the newest read of one kind of the engine the host has now, however
// old, to be shown as last reported: a []engine.ContainerInfo, an ImagesRead or
// an engine.ResourceInventory.
func (f *Fleet) Kept(id, kind string) (val any, at time.Time, ok bool) {
	engineID := f.engineOf(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.lastOf(flightKey(id, kind), engineID)
	if last == nil {
		return nil, time.Time{}, false
	}
	return last.val, last.at, true
}

// lastOf is the last read under key, if it is of the engine with engineID. An
// engine not known when it was read, or not known now, is not taken to be the
// same one. The caller holds the lock.
func (f *Fleet) lastOf(key, engineID string) *lastRead {
	if last := f.last[key]; last != nil && engineID != "" && last.engine == engineID {
		return last
	}
	return nil
}

// Latest is what the newest read of the host's containers that worked gave, and
// when it was made, which is zero if none has. ok is false when there is none, a
// read has failed since, or it is of an engine known to have been replaced.
// Unlike Containers it gives a reading whose engine's ID is not known, as that of
// Here is without Brine's own agent. It never asks the host and judges no age.
// The rows are not the caller's to change.
func (f *Fleet) Latest(id string) (rows []engine.ContainerInfo, at time.Time, ok bool) {
	key := flightKey(id, KindContainers)
	engineID := f.engineOf(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	last := f.last[key]
	if last == nil {
		return nil, time.Time{}, false
	}
	_, failed := f.failed[key]
	if failed || last.engine != "" && engineID != "" && last.engine != engineID {
		return nil, last.at, false
	}
	return last.val.([]engine.ContainerInfo), last.at, true
}

// ReadAt is when the host's containers were last read, or zero. It says nothing
// of what that reading is good for.
func (f *Fleet) ReadAt(id string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.last[flightKey(id, KindContainers)]; last != nil {
		return last.at
	}
	return time.Time{}
}

// Failing is whether the newest read of the host's containers failed, however
// long ago.
func (f *Fleet) Failing(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, failed := f.failed[flightKey(id, KindContainers)]
	return failed
}

// NoteEngine remembers the engine a host has. When it is another than the one
// noted before, what was read of the host is dropped and replaced is true.
func (f *Fleet) NoteEngine(id, engineID string) (replaced bool) {
	if engineID == "" {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	replaced = f.known[id] != "" && f.known[id] != engineID
	f.known[id] = engineID
	if replaced {
		for _, k := range kinds {
			delete(f.last, flightKey(id, k))
		}
	}
	return replaced
}

// Forget drops what was read of a host, once it is revoked.
func (f *Fleet) Forget(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range kinds {
		delete(f.last, flightKey(id, k))
		delete(f.failed, flightKey(id, k))
	}
	delete(f.known, id)
}
