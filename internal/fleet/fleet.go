// Package fleet reads what hosts run and keeps the last answer of each: the
// paired hosts, and the machine Brine runs on (Here). It shares one read between
// those who ask at the same time, remembers when it was made and why a later one
// failed, says what a reading is still good for, and reads every paired host's
// containers in the background.
//
// It only reads, and what it keeps is for showing and telling. A check before a
// change asks the host itself. It knows nothing of pages, requests or roles.
package fleet

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// ReadTimeout is how long a read of a host may take. It applies to reads only: a
// change has its own, longer deadline.
const ReadTimeout = 5 * time.Second

// What a host can be asked to list. Each is read on its own, once at a time.
const (
	KindContainers = "containers"
	KindImages     = "images"
	KindResources  = "resources"
	// KindImageList is the images without who uses them, which costs no list of
	// containers: for an answer that does not say it.
	KindImageList = "image-list"
)

var kinds = []string{KindContainers, KindImages, KindResources, KindImageList}

// ImagesRead is what a read of KindImages gives: the images, and the containers
// that use them, unless UsedByDown says those could not be read.
type ImagesRead struct {
	Images     []engine.ImageInfo
	Containers []engine.ContainerInfo
	UsedByDown bool
}

// ErrUnreadable is a read that the host answered without the inventory.
var ErrUnreadable = errors.New("the host did not give this inventory")

// Fleet reads hosts and keeps what it read. The exported fields may be changed
// before the first read.
type Fleet struct {
	// Engine is a paired host's engine. Reads go through it.
	Engine func(id string) engine.Engine
	// Here is the machine Brine runs on, if it is read.
	Here *Here
	// Timeout is how long one read of a paired host may take.
	Timeout time.Duration
	// Now is the clock that readings are timed by.
	Now func() time.Time

	dir hosts.Directory
	// waiting, if set, is told of each read that now waits for one in flight,
	// so that a test can hold the host until all of them do.
	waiting func()

	mu     sync.Mutex
	last   map[string]*lastRead   // by host and kind
	failed map[string]readFailure // by host and kind: the newest read, when it failed
	known  map[string]string      // the engine ID last noted for a host
	flight map[string]*readCall   // by host and kind
}

// New reads the hosts of dir, which may be nil.
func New(dir hosts.Directory) *Fleet {
	return &Fleet{
		dir: dir, Now: time.Now, Timeout: ReadTimeout,
		Engine: func(id string) engine.Engine { return hostengine.New(dir, id) },
		last:   map[string]*lastRead{},
		failed: map[string]readFailure{},
		known:  map[string]string{},
		flight: map[string]*readCall{},
	}
}

func flightKey(id, kind string) string { return id + "/" + kind }

type readCall struct {
	done chan struct{}
	// changes is engine.Changes() as the read began.
	changes uint64
	// shared is whether who began it takes a shared read (engine.SharedRead).
	shared bool
	val    any
	err    error
}

// recentRead is how fresh a list of containers must be to be used again by the
// read that needs it for something else, instead of asking the host twice.
const recentRead = 2 * time.Second

// Read lists one kind of a host's inventory, once at a time for each host and
// kind. A read that arrives while another is running shares its answer. The
// read ends after the timeout whatever the caller does. The answer is a
// []engine.ContainerInfo, an ImagesRead, an engine.ResourceInventory or, for
// KindImageList, a []engine.ImageInfo.
func (f *Fleet) Read(ctx context.Context, id, kind string) (any, error) {
	return f.ReadWithin(ctx, id, kind, 0)
}

// Anew, as ReadWithin's age, takes no result of an earlier read, however recent:
// only what a read made now, or running now, answers.
const Anew time.Duration = -1

// ReadWithin is Read, except that a result newer than age is used as it is,
// unless a read since has failed or it is not of the engine the host has now,
// both known. The check for one and for a read in flight are made together,
// so a read that ends in between cannot cause a second one.
func (f *Fleet) ReadWithin(ctx context.Context, id, kind string, age time.Duration) (any, error) {
	key := flightKey(id, kind)
	engineID := f.engineOf(id)
	// Those who ask at about the same time share one read of a host that
	// answers.
	if age == 0 && engine.IsSharedRead(ctx) && f.connected(id) {
		age = engine.SharedFor
	}
	current := engine.Changes()
	f.mu.Lock()
	_, failedSince := f.failed[key]
	if last := f.last[key]; age > 0 && last != nil && !failedSince && last.changes == current && f.Now().Sub(last.at) < age && last.engine != "" && last.engine == engineID {
		val := last.val
		f.mu.Unlock()
		return val, nil
	}
	call, running := f.flight[key]
	// A read that began before a change does not answer for after it.
	if !running || call.changes != current {
		call = &readCall{done: make(chan struct{}), changes: current, shared: engine.IsSharedRead(ctx)}
		f.flight[key] = call
		go f.run(id, kind, call)
	}
	f.mu.Unlock()
	if f.waiting != nil {
		f.waiting()
	}
	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *Fleet) run(id, kind string, call *readCall) {
	base, timeout := context.Background(), f.Timeout
	if here := f.here(id); here != nil {
		// Its engine is in this process and shares reads of its own, with the
		// pages that read it directly too.
		timeout = here.Timeout
		if call.shared {
			base = engine.SharedRead(base)
		}
	}
	ctx, cancel := context.WithTimeout(base, timeout)
	defer cancel()
	engineID := f.engineOf(id)
	val, err := f.fetch(ctx, id, kind)
	err = hostengine.ReadFailed(ctx, err)
	listed := f.listed(id)
	f.mu.Lock()
	key := flightKey(id, kind)
	if !listed || f.flight[key] != call {
		// Revoked or overtaken while it was read: nothing of it is kept.
	} else if err == nil {
		f.last[key] = &lastRead{val: val, at: f.Now(), engine: engineID, changes: call.changes}
		delete(f.failed, key)
	} else {
		f.failed[key] = readFailure{at: f.Now(), why: f.why(id, err)}
	}
	if f.flight[key] == call {
		delete(f.flight, key)
	}
	f.mu.Unlock()
	call.val, call.err = val, err
	close(call.done)
}

func (f *Fleet) fetch(ctx context.Context, id, kind string) (any, error) {
	eng := f.engineFor(id)
	switch kind {
	case KindImageList:
		return eng.ListImages(ctx)
	case KindImages:
		images, err := eng.ListImages(ctx)
		if err != nil {
			return nil, err
		}
		out := ImagesRead{Images: images}
		// Who uses an image is the containers' list, shared with that kind's reads.
		if rows, err := f.ReadWithin(ctx, id, KindContainers, recentRead); err == nil {
			out.Containers = rows.([]engine.ContainerInfo)
		} else {
			out.UsedByDown = true
		}
		return out, nil
	case KindResources:
		if !engine.Offers[engine.ResourceInventoryReader](eng) {
			return nil, ErrUnreadable
		}
		inv := eng.(engine.ResourceInventoryReader).ReadResourceInventory(ctx)
		if inv.Networks == nil && inv.Volumes == nil {
			// Neither list came, so this is a failed read, not an empty one.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ErrUnreadable
		}
		return inv, nil
	}
	return eng.ListContainers(ctx)
}

func (f *Fleet) engineFor(id string) engine.Engine {
	if here := f.here(id); here != nil {
		return here.Engine()
	}
	return f.Engine(id)
}

func (f *Fleet) connected(id string) bool {
	if f.here(id) != nil {
		return true
	}
	if f.dir == nil {
		return false
	}
	host, ok := f.dir.Get(id)
	return ok && host.Connected
}

// listed is whether the host is still one that is read.
func (f *Fleet) listed(id string) bool {
	if f.here(id) != nil || f.dir == nil {
		return true
	}
	_, ok := f.dir.Get(id)
	return ok
}

// engineOf is the engine ID that is known of a host now, or empty.
func (f *Fleet) engineOf(id string) string {
	if here := f.here(id); here != nil {
		return here.EngineID()
	}
	if f.dir == nil {
		return ""
	}
	host, ok := f.dir.Get(id)
	if !ok {
		return ""
	}
	return host.Description.GetEngine().GetId()
}
