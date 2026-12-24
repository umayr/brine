package agents

import (
	"slices"
	"sync"
	"time"
)

const (
	// A token makes callBurst calls at once, and then one each callEvery.
	callBurst = 60
	callEvery = time.Second
	// A check or plan runs Pkl, so it counts as this many calls.
	heavyCalls = 5
	// A stack is planned guessPlans times in guessTime for all the tokens
	// together that may not read variables' values.
	guessPlans = 20
	guessTime  = time.Hour
)

// limits count what each token does, in memory.
type limits struct {
	mu     sync.Mutex
	tokens map[string]*allowance
	// guesses are when each stack was planned in the last guessTime.
	guesses map[string][]time.Time
}

// guess counts one plan of the stack for a token without values.
func (l *limits) guess(stack string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.guesses == nil {
		l.guesses = map[string][]time.Time{}
	}
	since := time.Now().Add(-guessTime)
	for name, at := range l.guesses {
		if at = slices.DeleteFunc(at, func(t time.Time) bool { return !t.After(since) }); len(at) == 0 {
			delete(l.guesses, name)
		} else {
			l.guesses[name] = at
		}
	}
	if len(l.guesses[stack]) >= guessPlans {
		return ErrGuessing
	}
	l.guesses[stack] = append(l.guesses[stack], time.Now())
	return nil
}

type allowance struct {
	left    float64
	at      time.Time
	running bool // a check or plan
}

func (l *limits) of(token string) *allowance {
	at := time.Now()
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
