package auth

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/internal/store"
)

// limitedFile holds the tokens that are limited to stacks and rights, as
// hashes. It is apart from people.json.
const (
	limitedFile     = "limited-tokens.json"
	maxLimitedBytes = 4 << 20
)

// DefaultTokenDays is how long a new token is offered to last until an owner
// chooses otherwise.
const DefaultTokenDays = 90

// Right is what a limited token may do with its stacks. Each may do what the
// ones below it may.
type Right int

const (
	RightRead   Right = iota + 1 // what a viewer reads
	RightPlan                    // also plan, and check for updates
	RightDeploy                  // also apply, update, start, stop, restart and run jobs
)

var rightNames = map[Right]string{RightRead: "read", RightPlan: "plan", RightDeploy: "deploy"}

func (r Right) String() string { return rightNames[r] }

// ParseRight reads a right's name.
func ParseRight(name string) (Right, bool) {
	for right, n := range rightNames {
		if n == name {
			return right, true
		}
	}
	return 0, false
}

func (r Right) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

func (r *Right) UnmarshalText(text []byte) error {
	right, ok := ParseRight(string(text))
	if !ok {
		return errors.New("unknown right")
	}
	*r = right
	return nil
}

// role is the role whose view and checks a request with this right gets.
func (r Right) role() Role {
	if r <= RightRead {
		return RoleViewer
	}
	return RoleDeployer
}

// mostRight is the most a token of someone with role may do.
func mostRight(role Role) Right {
	switch {
	case role >= RoleDeployer:
		return RightDeploy
	case role == RoleViewer:
		return RightRead
	}
	return 0
}

// limitedRoutes are the only routes a limited token reaches, each with the right
// it needs. Any other is refused. The stack in the address is checked before the
// handler runs; a route without one has to leave out what [MayStack] refuses.
var limitedRoutes = map[string]Right{
	"GET /api/attention":                                        RightRead,
	"GET /api/stacks":                                           RightRead,
	"GET /api/stacks/{host}/{name}/containers":                  RightRead,
	"GET /api/stacks/{host}/{name}/updates":                     RightRead,
	"GET /api/stacks/{host}/{name}/snapshots":                   RightRead,
	"GET /api/stacks/{host}/{name}/backup":                      RightRead,
	"GET /api/stacks/{host}/{name}/requests":                    RightRead,
	"GET /api/stacks/{host}/{name}/requests/{id}":               RightRead,
	"GET /api/stacks/{host}/{name}/containers/{container}/logs": RightRead,
	"GET /api/stacks/{host}/{name}/jobs":                        RightRead,
	"GET /api/stacks/{host}/{name}/waiting":                     RightRead,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs":             RightRead,
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/log":   RightRead,
	"GET /api/runs":          RightRead,
	"GET /api/runs/{id}":     RightRead,
	"GET /api/routines":      RightRead,
	"GET /api/routines/{id}": RightRead,

	"GET /api/stacks/{host}/{name}/plan":          RightPlan,
	"POST /api/stacks/{host}/{name}/plan":         RightPlan,
	"POST /api/stacks/{host}/{name}/updates":      RightPlan,
	"GET /git/{host}/{name}.git/info/refs":        RightPlan,
	"POST /git/{host}/{name}.git/git-upload-pack": RightPlan,

	"DELETE /api/stacks/{host}/{name}/waiting":   RightDeploy,
	"POST /api/stacks/{host}/{name}/apply":       RightDeploy,
	"POST /api/stacks/{host}/{name}/update/pull": RightDeploy,
	"POST /api/stacks/{host}/{name}/update":      RightDeploy,
	"POST /api/stacks/{host}/{name}/start":       RightDeploy,
	"POST /api/stacks/{host}/{name}/stop":        RightDeploy,
	"POST /api/stacks/{host}/{name}/restart":     RightDeploy,
	"POST /api/stacks/{host}/{name}/job":         RightDeploy,

	"POST /api/stacks/{host}/{name}/jobs/{job}/run":             RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop": RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":           RightDeploy,
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":          RightDeploy,
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":      RightDeploy,
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":     RightDeploy,
}

// Limit is what a limited token is for. Groups of stacks belong here, beside
// Stacks, once there are any.
type Limit struct {
	Right  Right        `json:"right"`
	All    bool         `json:"all_stacks,omitempty"`
	Stacks []BoundStack `json:"stacks,omitempty"`
}

func (l Limit) valid() bool {
	return l.Right.String() != "" && l.All == (len(l.Stacks) == 0) && validStacks(l.Stacks)
}

func (l Limit) clone() *Limit {
	l.Stacks = slices.Clone(l.Stacks)
	return &l
}

// Bounds are the stacks that ctx's request may be about. bound is false when it
// is not held to any: a limited token for all stacks, or a person with a line
// for all, is not.
func Bounds(ctx context.Context) (stacks []BoundStack, bound bool) {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	chosen := info.limit != nil && !info.limit.All
	if info.held == nil {
		if !chosen {
			return nil, false
		}
		return info.limit.Stacks, true
	}
	for _, s := range info.held.stacks {
		if !chosen || covers(info.limit.Stacks, s.Ref(), s.Made) {
			stacks = append(stacks, s.BoundStack)
		}
	}
	return stacks, true
}

// Limited reports whether ctx's request is a limited token's, whether it is for
// chosen stacks or all of them, or a held person's.
func Limited(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	return info.limit != nil || info.held != nil
}

// MayStack reports whether ctx's request may be about this very stack, made
// then. Only a limited token and a held person are ever refused one.
func MayStack(ctx context.Context, id store.StackID, made time.Time) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	if info.limit != nil && !info.limit.All && !covers(info.limit.Stacks, id, made) {
		return false
	}
	return info.held == nil || info.held.level(id, made) > 0
}

var (
	ErrLimitedUnavailable = errors.New(limitedFile + " is damaged, unreadable or changed outside Brine; inspect it and restart Brine")
	ErrLimit              = errors.New("choose what the token may do, and up to 50 stacks or all of them")
	ErrTokenDays          = errors.New("choose from 1 to 365 days")
)

type storedLimited struct {
	// DefaultDays is how long a new token is offered to last; 0 is
	// DefaultTokenDays.
	DefaultDays int            `json:"default_days,omitempty"`
	Tokens      []limitedToken `json:"tokens"`
}

type limitedToken struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Hash    []byte    `json:"token_hash"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	// Person is as in storedToken.
	Person string `json:"person,omitempty"`
	// Used is the hour it was last used in.
	Used time.Time `json:"used,omitzero"`
	Limit
}

// limitedTokens is the live copy of limitedFile. Authenticator.mu guards it.
type limitedTokens struct {
	dir string
	storedLimited
	digest [sha256.Size]byte
	// broken: it could not be read, so no limited token is accepted and it is
	// never written.
	broken bool
}

func parseLimited(data []byte) (storedLimited, error) {
	var p storedLimited
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || len(p.Tokens) > maxTokens || p.DefaultDays < 0 || p.DefaultDays > 365 {
		return storedLimited{}, ErrLimitedUnavailable
	}
	seen := map[string]bool{}
	for _, t := range p.Tokens {
		if !t.Limit.valid() || t.ID == "" || !tokenName.MatchString(t.Name) || len(t.Hash) != sha256.Size || t.Expires.IsZero() ||
			(t.Person != "" && !strings.HasPrefix(t.Person, personPrefix)) || seen["id "+t.ID] || seen["name "+t.Name] {
			return storedLimited{}, ErrLimitedUnavailable
		}
		seen["id "+t.ID], seen["name "+t.Name] = true, true
	}
	return p, nil
}

// EnableLimitedTokens is startup-only, after EnablePeople: it loads the limited
// tokens kept in dir. A file that cannot be read is reported and accepts none;
// every other way in works without it.
func (a *Authenticator) EnableLimitedTokens(dir string) error {
	if !a.Enabled() || dir == "" {
		return nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ErrLimitedUnavailable
	}
	t := &limitedTokens{dir: abs, digest: sha256.Sum256(nil)}
	if _, statErr := os.Lstat(abs); !errors.Is(statErr, fs.ErrNotExist) {
		data, exists, readErr := readDocument(abs, limitedFile, maxLimitedBytes)
		if readErr != nil {
			err = ErrLimitedUnavailable
		} else if exists {
			t.storedLimited, err = parseLimited(data)
			t.digest = sha256.Sum256(data)
		}
	}
	t.broken = err != nil
	a.mu.Lock()
	defer a.mu.Unlock()
	a.limited = t
	return err
}

// SetStacks is startup-only: how to tell which stack an address's host and name
// mean, and when it was made. Of one that cannot be read it gives the ID with the
// error. Without it a token limited to chosen stacks reaches none. It is not
// given to New, as Brine reads its sign-in before it opens the stacks.
func (a *Authenticator) SetStacks(find func(host, name string) (store.StackID, time.Time, error)) {
	a.stackNamed = find
}

// changeLimitedLocked is changePeopleLocked for the limited tokens.
func (a *Authenticator) changeLimitedLocked(change func(*storedLimited) error) error {
	t := a.limited
	if t == nil || t.broken {
		return ErrLimitedUnavailable
	}
	next := storedLimited{DefaultDays: t.DefaultDays, Tokens: slices.Clone(t.Tokens)}
	var refused error
	digest, err := replaceDocument(t.dir, limitedFile, maxLimitedBytes, t.digest, func() (any, error) {
		refused = change(&next)
		return next, refused
	})
	switch {
	case refused != nil:
		return refused
	case errors.Is(err, errDocumentChanged):
		t.broken = true
		for _, one := range t.Tokens {
			a.endTokenLocked(one.ID)
		}
		return ErrLimitedUnavailable
	case err != nil:
		return ErrLimitedUnavailable
	}
	t.storedLimited, t.digest = next, digest
	return nil
}

// LimitedUnreadable reports that limitedFile cannot be used, so whether there
// are limited tokens is unknown and none is accepted.
func (a *Authenticator) LimitedUnreadable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.limited == nil || a.limited.broken
}

// TokenDays is how many days a new token is offered to last.
func (a *Authenticator) TokenDays() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tokenDays > 0 {
		return a.tokenDays
	}
	if a.limited == nil {
		return DefaultTokenDays
	}
	return cmp.Or(a.limited.DefaultDays, DefaultTokenDays)
}

// SetTokenDays changes TokenDays. Tokens that exist keep their end.
func (a *Authenticator) SetTokenDays(r *http.Request, days int) error {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || sess.role != RoleOwner {
		return ErrCredentialSession
	}
	if days < 1 || days > 365 {
		return ErrTokenDays
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if sess.life.Err() != nil {
		return ErrCredentialSession
	}
	return a.changeLimitedLocked(func(p *storedLimited) error { p.DefaultDays = days; return nil })
}

// CreateLimitedToken makes a token that does no more than limit says, as
// CreateToken makes one of a role.
func (a *Authenticator) CreateLimitedToken(r *http.Request, password, name string, limit Limit, life time.Duration) (string, error) {
	if !limit.valid() {
		return "", ErrLimit
	}
	if sess, ok := a.cookieSession(r); ok && sess.held {
		// Only stacks of theirs, so that nothing says which others exist.
		held := a.resolve(a.linesOf(sess.person))
		if slices.ContainsFunc(limit.Stacks, func(s BoundStack) bool { return held.level(s.Ref(), s.Made) == 0 }) {
			return "", ErrLimit
		}
	}
	made, err := a.mintToken(r, password, name, limit.Right.role(), life)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if made.sess.life.Err() != nil {
		return "", ErrCredentialSession
	}
	err = a.changeLimitedLocked(func(p *storedLimited) error {
		if a.tokenNamedLocked(made.name) {
			return ErrTokenInput
		}
		p.Tokens = slices.DeleteFunc(p.Tokens, func(t limitedToken) bool { return len(p.Tokens) >= maxTokens && !made.now.Before(t.Expires) })
		own := 0
		for _, t := range p.Tokens {
			if t.Person == made.sess.person && made.now.Before(t.Expires) {
				own++
			}
		}
		if len(p.Tokens) >= maxTokens || (made.sess.person != "" && own >= maxTokensOfPerson) {
			return ErrTokenLimit
		}
		p.Tokens = append(p.Tokens, limitedToken{ID: made.id, Name: made.name, Hash: hashToken(made.secret), Created: made.now, Expires: made.now.Add(life), Person: made.sess.person, Limit: *limit.clone()})
		return nil
	})
	if err != nil {
		return "", err
	}
	return made.secret, nil
}

// tokenNamedLocked reports whether a token of any kind has the name, which the
// audit log knows it by.
func (a *Authenticator) tokenNamedLocked(name string) bool {
	return a.people != nil && slices.ContainsFunc(a.people.Tokens, func(t storedToken) bool { return t.Name == name }) ||
		a.limited != nil && slices.ContainsFunc(a.limited.Tokens, func(t limitedToken) bool { return t.Name == name })
}

// limitedToken finds the live limited token a bearer presented. Its right is no
// more than what whoever made it may do now.
func (a *Authenticator) limitedToken(secret string) (info requestInfo, expires time.Time, revoked context.Context, ok bool) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return
	}
	got := hashToken(secret)
	var lines []Line
	// After the unlock below, as it reads the groups.
	defer func() {
		if ok && lines != nil {
			info = a.lined(info, lines, info.role)
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	// Whose a token is, is known from people.json.
	if a.limited == nil || a.limited.broken || a.people == nil || a.people.broken {
		return
	}
	at := -1
	for i, t := range a.limited.Tokens {
		if subtle.ConstantTimeCompare(got, t.Hash) == 1 {
			at = i
		}
	}
	if at < 0 {
		return
	}
	found := a.limited.Tokens[at]
	role, lines, expires, ok := a.holderLocked(found.Person, found.Expires)
	limit := found.Limit.clone()
	limit.Right = min(limit.Right, mostRight(role))
	if !ok || limit.Right == 0 {
		return info, expires, nil, false
	}
	if hour := a.now().UTC().Truncate(time.Hour); hour.After(found.Used) {
		// Not saved is no reason to refuse, nor to try again at every request.
		if a.changeLimitedLocked(func(p *storedLimited) error { p.Tokens[at].Used = hour; return nil }) != nil {
			if a.limited.broken {
				return info, expires, nil, false
			}
			a.limited.Tokens[at].Used = hour
		}
	}
	return requestInfo{method: "bearer", user: tokenActor(found.Name, found.Person), role: limit.Right.role(), holder: found.Person, limit: limit, token: found.ID}, expires, a.liveLocked(found.ID), true
}

// permitsLimited is what a limited token is refused with, or a status of 0 and
// info as the handler is to see it. A stack that is not the token's is answered
// as one that does not exist. A held person's token does no more than the
// person may, stack by stack.
func (a *Authenticator) permitsLimited(r *http.Request, info requestInfo) (requestInfo, int, string) {
	l := info.limit
	right := l.Right
	route, ok := a.route(r)
	need, listed := limitedRoutes[route]
	if info.held != nil {
		info.role = RoleViewer
		listed = listed && heldRoutes[route]
	}
	// What the person's role on every stack leaves of the token's right.
	if info.raised != nil {
		right = min(right, mostRight(info.raised.all.role()))
		info.role = right.role()
	}
	if !ok || !listed {
		return info, http.StatusForbidden, "this token is limited to stacks and does not reach this"
	}
	if host, name, inPath := a.routeStack(r); inPath {
		const none = "there is no such stack for this token"
		if !l.All && !a.bound(l.Stacks, host, name) {
			return info, http.StatusNotFound, none
		}
		if info.held != nil {
			level, stack := info.held.levelAt(host, name)
			if level == 0 {
				return info, http.StatusNotFound, none
			}
			right = min(right, mostRight(level.role()))
			info.role, info.heldStack = right.role(), &stack
		}
		if info.raised != nil {
			if level, stack := info.raised.levelAt(host, name); level > 0 {
				right = min(l.Right, mostRight(level.role()))
				info.role, info.heldStack = right.role(), &stack
			}
		}
	}
	if right < need {
		return info, http.StatusForbidden, "this token may not do this"
	}
	return info, 0, ""
}

// bound reports whether the stack that has the host and name now is one of stacks.
func (a *Authenticator) bound(stacks []BoundStack, host, name string) bool {
	if a.stackNamed == nil {
		return false
	}
	id, made, err := a.stackNamed(host, name)
	return err == nil && covers(stacks, id, made)
}
