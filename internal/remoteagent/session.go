// Package remoteagent composes a pinned transport and a verified agent session.
// It does not enforce registry freshness or authorize interactive actions.
package remoteagent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentclient"
	"github.com/umayr/brine/internal/targetregistry"
)

var ErrInventoryLimit = errors.New("remoteagent: inventory pagination limit exceeded or cursor repeated")

// Config supplies local request settings; all endpoint details come from Record.
type Config struct {
	Timeout time.Duration
}

type client interface {
	Session(context.Context) (string, error)
	Inventory(context.Context, string, *string, int) (agentclient.InventoryPage, error)
	Inspect(context.Context, string, string) (agentclient.InspectResult, error)
	Logs(context.Context, string, string, agentclient.LogOptions, func(context.Context, agentclient.LogEvent) error) error
	Close() error
}

// ContainerMemory reads only through the pinned HTTPS monitor client.
func (s *Session) ContainerMemory(ctx context.Context, id string) (agentclient.ContainerMemory, error) {
	c, ok := s.client.(*agentclient.Client)
	if !ok {
		return agentclient.ContainerMemory{}, agentclient.ErrContainerMemoryUnsupported
	}
	return c.ReadContainerMemory(ctx, s.epoch, id)
}

// ContainerMetrics reads only through the pinned HTTPS monitor client.
func (s *Session) ContainerMetrics(ctx context.Context, id string) (agentclient.ContainerMetrics, error) {
	c, ok := s.client.(*agentclient.Client)
	if !ok {
		return agentclient.ContainerMetrics{}, agentclient.ErrContainerMetricsUnsupported
	}
	return c.ReadContainerMetrics(ctx, s.epoch, id)
}

type httpsPinMismatchError struct{}

func (httpsPinMismatchError) Error() string { return "remoteagent: target unavailable" }
func (httpsPinMismatchError) Unwrap() error { return agentclient.ErrTLSPinMismatch }

// Open verifies a fresh challenge on the pinned HTTPS connection. ctx owns the
// session's lifetime and must be cancelled on registry updates. The record must
// be rechecked by the caller before use and before delivering results.
func Open(ctx context.Context, r targetregistry.Record, cfg Config) (*Session, error) {
	if ctx == nil {
		return nil, errors.New("remoteagent: nil context")
	}
	if r.HTTPSAddress == "" {
		return nil, errors.New("remoteagent: invalid target")
	}
	if r.Validate() != nil {
		return nil, errors.New("remoteagent: invalid target")
	}
	p, err := agentclient.ParsePairing([]byte(r.HTTPSPairing))
	if err != nil {
		return nil, errors.New("remoteagent: target unavailable")
	}
	request := ctx
	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		request, cancel = context.WithTimeout(ctx, cfg.Timeout)
		defer cancel()
	}
	c, epoch, err := p.Open(ctx, request, r.HTTPSAddress)
	if err != nil || epoch == "" {
		if c != nil {
			_ = c.Close()
		}
		if errors.Is(err, agentclient.ErrTLSPinMismatch) {
			return nil, httpsPinMismatchError{}
		}
		return nil, errors.New("remoteagent: target unavailable")
	}
	return &Session{client: c, epoch: epoch}, nil
}

// Session owns the verified connection. Successful Open verifies the pinned
// HTTPS identity, not user consent.
type Session struct {
	client   client
	epoch    string
	once     sync.Once
	closeErr error
}

func (s *Session) Close() error {
	s.once.Do(func() {
		s.closeErr = s.client.Close()
	})
	return s.closeErr
}
func (s *Session) fail(err error) error {
	if err != nil {
		return errors.Join(err, s.Close())
	}
	return nil
}

// Inventory returns all pages or an error, never a partial result. maxPages is
// an explicit resource bound; a further cursor or repeated cursor fails closed.
func (s *Session) Inventory(ctx context.Context, maxPages int) ([]agentclient.InventoryItem, error) {
	return s.inventory(ctx, maxPages, false)
}

type restartInventoryClient interface {
	InventoryWithRestartCounts(context.Context, string, *string, int) (agentclient.InventoryPage, error)
}

// InventoryWithRestartCounts is Inventory with the restart-count opt-in. Items
// carry RestartReported only when the agent honoured it for their page. A client
// without the capability, an unsupported agent or an oversized page falls back
// to plain pages; no count is then reported, and none is ever invented.
func (s *Session) InventoryWithRestartCounts(ctx context.Context, maxPages int) ([]agentclient.InventoryItem, error) {
	return s.inventory(ctx, maxPages, true)
}

func (s *Session) inventory(ctx context.Context, maxPages int, restarts bool) ([]agentclient.InventoryItem, error) {
	rc, canRestarts := s.client.(restartInventoryClient)
	restarts = restarts && canRestarts
	if maxPages < 1 || maxPages > 1000 {
		return nil, s.fail(errors.New("remoteagent: invalid page bound"))
	}
	var out []agentclient.InventoryItem
	var cursor *string
	seen := map[string]bool{}
	lastID := ""
	for i := 0; i < maxPages; i++ {
		var p agentclient.InventoryPage
		var err error
		if restarts {
			p, err = rc.InventoryWithRestartCounts(ctx, s.epoch, cursor, 100)
			if p.RestartFallback != "" {
				restarts = false // one fallback per poll; later pages stay plain
			}
		} else {
			p, err = s.client.Inventory(ctx, s.epoch, cursor, 100)
		}
		if err != nil {
			return nil, s.fail(err)
		}
		for _, item := range p.Items {
			if item.ID == "" || (lastID != "" && item.ID <= lastID) {
				return nil, s.fail(errors.New("remoteagent: inventory IDs not strictly increasing"))
			}
			lastID = item.ID
		}
		out = append(out, p.Items...)
		if p.NextCursor == nil {
			return out, nil
		}
		next := *p.NextCursor
		if next == "" || seen[next] {
			return nil, s.fail(ErrInventoryLimit)
		}
		seen[next] = true
		cursor = &next
	}
	return nil, s.fail(ErrInventoryLimit)
}

// Capabilities is optional for legacy transports; absence is unavailable,
// never an empty capability set or authorization to invoke a method.
func (s *Session) Capabilities(ctx context.Context) ([]string, error) {
	c, ok := s.client.(interface {
		Capabilities(context.Context, string) ([]string, error)
	})
	if !ok {
		return nil, errors.New("remoteagent: capabilities unavailable")
	}
	return c.Capabilities(ctx, s.epoch)
}

func (s *Session) Inspect(ctx context.Context, id string) (agentclient.InspectResult, error) {
	v, err := s.client.Inspect(ctx, s.epoch, id)
	if err != nil {
		return agentclient.InspectResult{}, s.fail(err)
	}
	return v, nil
}

// Logs is synchronous; emit must return before Logs returns. Cancellation and
// callback errors terminate the session rather than redialing.
func (s *Session) Logs(ctx context.Context, id string, opts agentclient.LogOptions, emit func(context.Context, agentclient.LogEvent) error) error {
	return s.fail(s.client.Logs(ctx, s.epoch, id, opts, emit))
}
