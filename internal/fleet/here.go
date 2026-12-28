package fleet

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/client"

	"github.com/umayr/brine/internal/engine"
)

// Here is a host that the directory does not list: the machine Brine runs on. It
// is read as any other, is always connected, and no Watcher reads it, as its
// containers are sampled apart.
type Here struct {
	ID string
	// Engine is its engine.
	Engine func() engine.Engine
	// EngineID is the ID of that engine, or "" while it is not known. It asks
	// nothing.
	EngineID func() string
	// Timeout is how long one read of it may take.
	Timeout time.Duration
}

// here is the Here with this ID, or nil.
func (f *Fleet) here(id string) *Here {
	if f.Here != nil && f.Here.ID == id {
		return f.Here
	}
	return nil
}

// why is FailureOf for a host. The engine of Here gives its own errors, where an
// agent gives a reason, so those an agent takes as the engine not answering are
// taken so here.
func (f *Fleet) why(id string, err error) Failure {
	why := FailureOf(err)
	if why == ReadFailed && f.here(id) != nil && (client.IsErrConnectionFailed(err) || cerrdefs.IsUnavailable(err) || errors.Is(err, io.ErrUnexpectedEOF)) {
		return EngineDown
	}
	return why
}

// ReadContainers reads the host's containers now and says what is then known of
// them. What it gives is Known also where the engine's ID, which keeping a
// reading takes, is not known. err is why this read gave nothing, which the
// caller's ctx ending is too. The rows are the caller's to change.
func (f *Fleet) ReadContainers(ctx context.Context, id string) (Reading, error) {
	val, err := f.Read(ctx, id, KindContainers)
	if err == nil {
		return Reading{State: Known, Containers: slices.Clone(val.([]engine.ContainerInfo)), At: f.Now()}, nil
	}
	out := f.Containers(id)
	out.Containers = slices.Clone(out.Containers)
	if out.State == Known {
		out.State = OutOfDate
	}
	if out.Why == "" {
		out.Why, out.FailedAt = f.why(id, err), f.Now()
	}
	return out, err
}
