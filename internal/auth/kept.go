package auth

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"slices"
	"time"

	"github.com/umayr/brine/internal/store"
)

// Grant is who a request was from, kept so that work that waits is done for them
// later with whatever they may do by then. It holds no secret.
type Grant struct {
	Method string `json:"method"` // cookie, bearer or none
	User   string `json:"user"`
	// Person is the handle of who signed in through the provider; empty for the
	// local owner.
	Person string `json:"person,omitempty"`
	// Token is the ID of the personal or limited token that sent it.
	Token   string `json:"token,omitempty"`
	Limited bool   `json:"limited,omitempty"`
	// Key names the owner's API token, so that a new one ends what the old one
	// left waiting.
	Key string `json:"key,omitempty"`
}

// Grant keeps who ctx's request is from. Work Brine does on its own is from
// nobody.
func (a *Authenticator) Grant(ctx context.Context) (Grant, bool) {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	g := Grant{Method: info.method, User: info.user, Person: info.person}
	switch info.method {
	case "cookie", "none":
		return g, true
	case "bearer":
		g.Person, g.Token, g.Limited = info.holder, info.token, info.limit != nil
		if info.proposer != nil || info.ownerKey == (g.Token != "") {
			return Grant{}, false
		}
		if info.ownerKey {
			// The owner's token has no ID.
			a.mu.Lock()
			defer a.mu.Unlock()
			g.Key = keyName(a.tokenHash)
		}
		return g, true
	}
	return Grant{}, false
}

// tokenID is the ID of the personal token secret is, or "".
func (a *Authenticator) tokenID(secret string) string {
	got := hashToken(secret)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return ""
	}
	var id string
	for _, t := range a.people.Tokens {
		if subtle.ConstantTimeCompare(got, t.Hash) == 1 {
			id = t.ID
		}
	}
	return id
}

func keyName(hash []byte) string {
	sum := sha256.Sum256(hash)
	return hex.EncodeToString(sum[:8])
}

// Resume is ctx as a request of g's about the stack made then would be now, or
// false when whoever g is may no longer deploy it. It is read from what is kept,
// so it holds after a restart, and a session's end changes nothing. What cannot
// be read allows nothing.
func (a *Authenticator) Resume(ctx context.Context, g Grant, stack store.StackID, made time.Time) (context.Context, bool) {
	info, lines, ok := a.resume(g)
	if ok && lines != nil {
		most := info.role
		info = a.lined(info, lines, most)
		info.heldStack = &BoundStack{ID: stack, Made: made}
		role := cmp.Or(info.held, info.raised).level(stack, made).role()
		if info.limit == nil {
			info.role = min(most, role)
		} else {
			info.limit.Right = min(info.limit.Right, mostRight(role))
			info.role = info.limit.Right.role()
			ok = info.limit.Right >= RightDeploy
		}
	}
	if !ok || info.role < RoleDeployer {
		return ctx, false
	}
	return withInfo(ctx, info), true
}

// ResumeAll is Resume for work over any stack: false unless whoever g is may
// deploy every stack now.
func (a *Authenticator) ResumeAll(ctx context.Context, g Grant) (context.Context, bool) {
	info, lines, ok := a.resume(g)
	// Lines give a role on every stack where one of them is for all, as
	// [Authenticator.Standing] has it.
	if ok && lines != nil {
		info = a.lined(info, lines, info.role)
		ok = info.raised != nil
	}
	if !ok || info.limit != nil || info.role < RoleDeployer {
		return ctx, false
	}
	return withInfo(ctx, info), true
}

// resume also gives the lines of a held person, whose role is then the most any
// of them gives.
func (a *Authenticator) resume(g Grant) (requestInfo, []Line, bool) {
	info := requestInfo{method: g.Method, user: g.User, person: g.Person}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case g.Method == "none":
		info.role = RoleOwner
		return info, nil, a.noAuth
	case g.Method == "cookie" && g.Person == "":
		info.role = RoleOwner // the local owner's
		return info, nil, true
	case g.Method != "cookie" && g.Method != "bearer":
		return info, nil, false
	}
	if g.Method == "bearer" {
		info.person, info.holder, info.token = "", g.Person, g.Token
	}
	if g.Method == "bearer" && g.Token == "" {
		info.role = RoleOwner
		return info, nil, a.tokenHash != nil && g.Key == keyName(a.tokenHash)
	}
	if a.people == nil || a.people.broken {
		return info, nil, false
	}
	if g.Token == "" { // a person's own
		var seen storedPerson
		if p := a.people.person(g.Person); p != nil {
			seen = *p
		}
		role, lines, _, ok := a.holderLocked(g.Person, seen.Seen.Add(seenFor))
		info.role = role
		return info, lines, ok
	}
	if g.Limited {
		if a.limited == nil || a.limited.broken {
			return info, nil, false
		}
		i := slices.IndexFunc(a.limited.Tokens, func(t limitedToken) bool { return t.ID == g.Token })
		if i < 0 {
			return info, nil, false
		}
		t := a.limited.Tokens[i]
		role, lines, _, ok := a.holderLocked(t.Person, t.Expires)
		info.limit = t.Limit.clone()
		info.limit.Right = min(info.limit.Right, mostRight(role))
		info.role = info.limit.Right.role()
		return info, lines, ok && info.limit.Right >= RightDeploy
	}
	i := slices.IndexFunc(a.people.Tokens, func(t storedToken) bool { return t.ID == g.Token })
	if i < 0 || a.people.Tokens[i].Proposal != nil {
		return info, nil, false
	}
	t := a.people.Tokens[i]
	held, lines, _, ok := a.holderLocked(t.Person, t.Expires)
	role, _ := ParseRole(t.Role)
	info.role = min(role, held)
	return info, lines, ok
}
