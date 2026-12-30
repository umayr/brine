package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"slices"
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

// Resume is ctx as a request of g's would be now, or false when whoever g is may
// no longer deploy. It is read from what is kept, so it holds after a restart,
// and a session's end changes nothing. What cannot be read allows nothing.
func (a *Authenticator) Resume(ctx context.Context, g Grant) (context.Context, bool) {
	info, ok := a.resume(g)
	if !ok || info.role < RoleDeployer {
		return ctx, false
	}
	return withInfo(ctx, info), true
}

func (a *Authenticator) resume(g Grant) (requestInfo, bool) {
	info := requestInfo{method: g.Method, user: g.User, person: g.Person}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case g.Method == "none":
		info.role = RoleOwner
		return info, a.noAuth
	case g.Method == "cookie" && g.Person == "":
		info.role = RoleOwner // the local owner's
		return info, true
	case g.Method != "cookie" && g.Method != "bearer":
		return info, false
	}
	if g.Method == "bearer" {
		info.person, info.holder, info.token = "", g.Person, g.Token
	}
	if g.Method == "bearer" && g.Token == "" {
		info.role = RoleOwner
		return info, a.tokenHash != nil && g.Key == keyName(a.tokenHash)
	}
	if a.people == nil || a.people.broken {
		return info, false
	}
	if g.Token == "" { // a person's own
		var seen storedPerson
		if p := a.people.person(g.Person); p != nil {
			seen = *p
		}
		role, _, ok := a.holderLocked(g.Person, seen.Seen.Add(seenFor))
		info.role = role
		return info, ok
	}
	if g.Limited {
		if a.limited == nil || a.limited.broken {
			return info, false
		}
		i := slices.IndexFunc(a.limited.Tokens, func(t limitedToken) bool { return t.ID == g.Token })
		if i < 0 {
			return info, false
		}
		t := a.limited.Tokens[i]
		role, _, ok := a.holderLocked(t.Person, t.Expires)
		info.limit = t.Limit.clone()
		info.limit.Right = min(info.limit.Right, mostRight(role))
		info.role = info.limit.Right.role()
		return info, ok && info.limit.Right >= RightDeploy
	}
	i := slices.IndexFunc(a.people.Tokens, func(t storedToken) bool { return t.ID == g.Token })
	if i < 0 || a.people.Tokens[i].Proposal != nil {
		return info, false
	}
	t := a.people.Tokens[i]
	held, _, ok := a.holderLocked(t.Person, t.Expires)
	role, _ := ParseRole(t.Role)
	info.role = min(role, held)
	return info, ok
}
