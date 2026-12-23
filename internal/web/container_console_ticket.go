package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

const consoleLaunchTTL = 30 * time.Second

// consoleLaunchGate admits one pending launch or active attachment at a time.
// Its zero value is ready for use.
type consoleLaunchGate struct {
	mu      sync.Mutex
	pending *consolePendingLaunch
	active  *consoleAttachment
}

type consolePendingLaunch struct {
	ticketHash  [sha256.Size]byte
	sessionHash [sha256.Size]byte
	containerID string
	expires     time.Time
	// session ends when whoever was given the ticket is signed out.
	session context.Context
}

// consoleAttachment is compared by pointer identity; the blank byte keeps it
// non-zero-sized so distinct allocations never share an address.
type consoleAttachment struct{ _ byte }

func (g *consoleLaunchGate) issue(containerID, sessionBinding string, now time.Time) (string, bool) {
	return g.issueFor(context.Background(), containerID, sessionBinding, now)
}

// issueFor issues a ticket that dies when session ends.
func (g *consoleLaunchGate) issueFor(session context.Context, containerID, sessionBinding string, now time.Time) (string, bool) {
	if containerID == "" || sessionBinding == "" {
		return "", false
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.pending != nil && (!now.Before(g.pending.expires) || g.pending.session.Err() != nil) {
		g.pending = nil
	}
	if g.pending != nil || g.active != nil {
		return "", false
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", false
	}
	ticket := base64.RawURLEncoding.EncodeToString(random[:])
	g.pending = &consolePendingLaunch{
		ticketHash:  sha256.Sum256([]byte(ticket)),
		sessionHash: sha256.Sum256([]byte(sessionBinding)),
		containerID: containerID,
		expires:     now.Add(consoleLaunchTTL),
		session:     session,
	}
	return ticket, true
}

func (g *consoleLaunchGate) claim(ticket, containerID, sessionBinding string, now time.Time) (func(), bool) {
	if len(ticket) != 43 || containerID == "" || sessionBinding == "" {
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	p := g.pending
	if p == nil {
		return nil, false
	}
	if !now.Before(p.expires) || p.session.Err() != nil {
		g.pending = nil
		return nil, false
	}
	ticketHash := sha256.Sum256([]byte(ticket))
	sessionHash := sha256.Sum256([]byte(sessionBinding))
	ticketOK := subtle.ConstantTimeCompare(ticketHash[:], p.ticketHash[:])
	sessionOK := subtle.ConstantTimeCompare(sessionHash[:], p.sessionHash[:])
	if ticketOK&sessionOK != 1 || containerID != p.containerID {
		return nil, false
	}
	g.pending = nil
	attachment := &consoleAttachment{}
	g.active = attachment
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.active == attachment {
			g.active = nil
		}
	}, true
}
