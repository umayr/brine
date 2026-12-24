package agents

import (
	"sync"
	"time"
)

const (
	// A token makes callBurst calls at once, and then one each callEvery.
	callBurst = 60
	callEvery = time.Second
	// A check or plan runs Pkl, so it counts as this many calls.
	heavyCalls = 5
)

// limits count what each token does, in memory.
type limits struct {
	mu     sync.Mutex
	now    func() time.Time // for tests
	tokens map[string]*allowance
}

type allowance struct {
	left    float64
	at      time.Time
	running bool // a check or plan
}

func (l *limits) of(token string) *allowance {
	now := time.Now
	if l.now != nil {
		now = l.now
	}
	at := now()
	a := l.tokens[token]
	if a == nil {
		if l.tokens == nil {
			l.tokens = map[string]*allowance{}
		}
		a = &allowance{left: callBurst, at: at}
		l.tokens[token] = a
	}
	a.left = min(callBurst, a.left+max(0, at.Sub(a.at).Seconds()/callEvery.Seconds()))
	a.at = at
	// Those who used nothing lately need no entry.
	for id, other := range l.tokens {
		if id != token && !other.running && at.Sub(other.at) > callBurst*callEvery {
			delete(l.tokens, id)
		}
	}
	return a
}

// call counts one call.
func (l *limits) call(token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.of(token)
	if a.left < 1 {
		return ErrTooMany
	}
	a.left--
	return nil
}

// heavy counts a check or plan, of which a token has one at a time.
func (l *limits) heavy(token string) (release func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.of(token)
	if a.running {
		return nil, ErrBusyAgent
	}
	if a.left < heavyCalls {
		return nil, ErrTooMany
	}
	a.left -= heavyCalls
	a.running = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		a.running = false
	}, nil
}

// ResetLimits forgets what each token did, for tests.
func (s *Service) ResetLimits() {
	s.limits.mu.Lock()
	defer s.limits.mu.Unlock()
	s.limits.tokens = nil
}
