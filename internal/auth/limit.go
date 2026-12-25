package auth

import (
	"container/heap"
	"time"
)

const (
	maxAttempts              = 20
	attemptWindow            = 5 * time.Minute
	maxTracked               = 10_000
	maxConcurrentDerivations = 4
)

type attempt struct {
	key   string
	count int
	reset time.Time
	index int
}

// attemptHeap contains exactly one entry per key, ordered by expiry.
type attemptHeap []*attempt

func (h attemptHeap) Len() int           { return len(h) }
func (h attemptHeap) Less(i, j int) bool { return h[i].reset.Before(h[j].reset) }
func (h attemptHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *attemptHeap) Push(x any) {
	att := x.(*attempt)
	att.index = len(*h)
	*h = append(*h, att)
}
func (h *attemptHeap) Pop() any {
	old := *h
	n := len(old)
	att := old[n-1]
	old[n-1] = nil
	att.index = -1
	*h = old[:n-1]
	return att
}

// attemptTable is a bounded count of attempts by key: a network, a session or
// a person.
type attemptTable struct {
	attempts    map[string]*attempt
	expirations attemptHeap
}

// allowAttempt atomically reserves one attempt in a fixed window. Successful
// logins count too: clearing on success would let overlapping requests or a
// known password bypass the admission limit.
func (a *Authenticator) allowAttempt(key string) bool { return a.allow(&a.attemptTable, key) }

// allowStart is allowAttempt for sign-ins through the provider, counted in a
// table of their own: a start costs its sender nothing, so filling that table
// must not refuse anyone the password.
func (a *Authenticator) allowStart(network string) bool { return a.allow(&a.starts, network) }

func (a *Authenticator) allow(t *attemptTable, key string) bool {
	a.attemptMu.Lock()
	defer a.attemptMu.Unlock()
	now := a.now()
	att := t.attempts[key]
	if att == nil {
		if len(t.attempts) >= maxTracked {
			// The oldest makes room, though its window may still run: refusing
			// the newcomer would let whoever has this many addresses keep
			// everyone else out, and having them is worth more tries than this.
			oldest := heap.Pop(&t.expirations).(*attempt)
			delete(t.attempts, oldest.key)
		}
		if t.attempts == nil {
			t.attempts = make(map[string]*attempt)
		}
		att = &attempt{key: key, reset: now.Add(attemptWindow)}
		t.attempts[key] = att
		heap.Push(&t.expirations, att)
	} else if !now.Before(att.reset) {
		att.count = 0
		att.reset = now.Add(attemptWindow)
		heap.Fix(&t.expirations, att.index)
	}
	if att.count >= maxAttempts {
		return false
	}
	att.count++
	return true
}
