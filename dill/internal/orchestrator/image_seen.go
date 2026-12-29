package orchestrator

import (
	"context"
	"sync"
	"sync/atomic"

	imagetypes "github.com/docker/docker/api/types/image"
)

// seenImages are the images a DockerEngine has inspected by ID, which names
// their content. One inspect takes milliseconds, and every container of an image
// asks for it again. An engine lives for one command.
type seenImages struct{ byID atomic.Pointer[sync.Map] }

// inspect reads the image of an ID once. A read that failed is made again.
func (s *seenImages) inspect(ctx context.Context, id string, read func(context.Context, string) (imagetypes.InspectResponse, error)) (imagetypes.InspectResponse, error) {
	seen := s.byID.Load()
	if seen == nil {
		s.byID.CompareAndSwap(nil, &sync.Map{})
		seen = s.byID.Load()
	}
	if data, ok := seen.Load(id); ok {
		return data.(imagetypes.InspectResponse), nil
	}
	data, err := read(ctx, id)
	if err == nil {
		seen.Store(id, data)
	}
	return data, err
}

// forget is for a pull or a removal: where an engine keeps images of several
// platforms under one ID, either can change what the ID reads as. A read that
// is under way is kept nowhere.
func (s *seenImages) forget() { s.byID.Store(nil) }
