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
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// people.json holds who has signed in through the provider and the personal API
// tokens, as hashes. It is apart from credentials.json.
const peopleFile = "people.json"

const (
	// TokenPrefix starts every personal token.
	TokenPrefix = "brt_"
	// MaxTokenLife is the longest a personal token lasts.
	MaxTokenLife = 366 * 24 * time.Hour

	// The limits keep the document within maxPeopleBytes, so that a change
	// which takes access away can always be written.
	maxPeopleBytes    = 4 << 20
	maxTokens         = 100
	maxTokensOfPerson = 10
	maxPeople         = 200
	// maxRetired bounds the handles kept for people who are no longer listed.
	maxRetired = 2000
	// lowRoom is how many places left in the list make it worth saying.
	lowRoom      = 10
	maxWaiting   = 50
	maxSubject   = 255 // as OpenID Connect limits it
	maxNameRunes = 64
	maxEmail     = 254
	maxHandle    = 32

	// waitingFor is how long someone waits for a role before their place may go
	// to someone else.
	waitingFor = 30 * 24 * time.Hour
	// seenFor is how long after their last sign-in a person's tokens work, so
	// that someone removed at the provider loses them.
	seenFor = 30 * 24 * time.Hour
	// freshFor is how long after signing in through the provider a session may
	// do what otherwise needs the local password.
	freshFor = 10 * time.Minute
)

// tokenName keeps a token's name to what cannot be read as another name in the
// audit log.
var tokenName = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

// personPrefix and tokenPrefix start the names the audit log gives those who are
// not the local owner, whose own name may not start with either.
const (
	personPrefix = "sso:"
	tokenPrefix  = "token:"
)

func reservedName(name string) bool {
	name = strings.ToLower(name)
	return strings.HasPrefix(name, personPrefix) || strings.HasPrefix(name, tokenPrefix)
}

var (
	ErrTokensUnavailable = errors.New("people.json is damaged, unreadable or changed outside Brine; inspect it and restart Brine")
	ErrTokenInput        = errors.New("a token needs an unused name of up to 64 lowercase letters, digits, dots, dashes or underscores, a role and an end date within a year")
	ErrProposal          = errors.New("choose at least one stack, or allow proposing new ones")
	ErrTokenLimit        = errors.New("there are too many tokens; revoke one first")
	ErrTokenNotFound     = errors.New("that token no longer exists")
	ErrSignInAgain       = errors.New("sign in again, or give the owner password")
	ErrPersonNotFound    = errors.New("that person is not listed")
	ErrRoleFromProvider  = errors.New("roles come from the provider's groups")
	ErrPersonRole        = errors.New("choose viewer, deployer or owner")
)

type storedPeople struct {
	People []storedPerson `json:"people,omitempty"`
	Tokens []storedToken  `json:"tokens"`
	// Retired are the handles of those who once had a role and are no longer
	// listed. Nobody else is given one, and its holder gets it back.
	Retired []retiredPerson `json:"retired,omitempty"`
}

type retiredPerson struct {
	Handle string `json:"handle"`
	Key    []byte `json:"key"` // see personKey
}

// personKey stands for an issuer and subject where only a match is needed.
func personKey(issuer, subject string) []byte {
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	return sum[:]
}

func (p *storedPeople) retired(handle string) bool {
	return slices.ContainsFunc(p.Retired, func(r retiredPerson) bool { return r.Handle == handle })
}

// forget unlists those gone matches. With no room left to keep the handle of
// one who had a role, they stay listed.
func (p *storedPeople) forget(gone func(storedPerson) bool) {
	p.People = slices.DeleteFunc(p.People, func(x storedPerson) bool {
		if !gone(x) || (x.Had && len(p.Retired) >= maxRetired) {
			return false
		}
		if x.Had {
			p.Retired = append(p.Retired, retiredPerson{Handle: x.Handle, Key: personKey(x.Issuer, x.Subject)})
		}
		return true
	})
}

// storedPerson is someone who signed in through the provider. They are matched
// on Issuer and Subject only; Handle is what Brine calls them, and no other
// person is ever given it.
type storedPerson struct {
	Handle  string `json:"handle"`
	Issuer  string `json:"issuer"`
	Subject string `json:"sub"`
	Name    string `json:"name,omitempty"`
	// Email is what the provider last said, and Verified whether it said it
	// had checked it.
	Email    string `json:"email,omitempty"`
	Verified bool   `json:"email_verified,omitempty"`
	// Role is empty for someone who has none: waiting for one, or in no group.
	Role string `json:"role,omitempty"`
	// Lines are what they have instead of a role; never both.
	Lines []Line `json:"lines,omitempty"`
	// Had is set once they have had a role or lines.
	Had      bool      `json:"had,omitempty"`
	Disabled bool      `json:"disabled,omitempty"`
	Seen     time.Time `json:"seen"`
}

func (p storedPerson) role() Role {
	role, _ := ParseRole(p.Role)
	if p.Disabled {
		return 0
	}
	return role
}

type storedToken struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Role    string    `json:"role"`
	Hash    []byte    `json:"token_hash"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
	// Person is the handle of whose token it is; empty for the local owner's.
	Person string `json:"person,omitempty"`
	// Proposal is set for the role "propose" and no other. A Brine that knows
	// neither refuses the whole document, so it never takes the token for one of
	// another role.
	Proposal *Proposal `json:"proposal,omitempty"`
}

// Token is what may be shown of a personal token.
type Token struct {
	ID, Name, Person string
	Role             Role
	Created, Expires time.Time
	Expired          bool
	// Proposal is what a token that only proposes changes may do, or nil.
	Proposal *Proposal
	// Limit is what a limited token is for, or nil. Its Role is 0, and Used is
	// the hour it was last used in, zero for never.
	Limit *Limit
	Used  time.Time
}

// Person is what may be shown of someone who signed in through the provider.
type Person struct {
	Handle, Name   string
	Subject, Email string
	Verified       bool // the provider says it checked Email
	Role           Role // 0: no access, unless there are Lines
	Lines          []Line
	Disabled       bool
	Seen           time.Time
}

// people is the live copy of people.json. Authenticator.mu guards it.
type people struct {
	dir string
	storedPeople
	digest [sha256.Size]byte // of the document, or of nothing when there is none
	// broken: the document could not be read, so no token is accepted, nobody
	// signs in through the provider and it is never written.
	broken bool
	// revoked ends what a token has open, by token ID.
	revoked map[string]revocation
}

type revocation struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (p *storedPeople) person(handle string) *storedPerson {
	for i := range p.People {
		if p.People[i].Handle == handle {
			return &p.People[i]
		}
	}
	return nil
}

func parsePeople(data []byte) (storedPeople, error) {
	invalid := errors.New("invalid people document")
	var p storedPeople
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || len(p.Tokens) > maxTokens || len(p.People) > maxPeople || len(p.Retired) > maxRetired {
		return storedPeople{}, invalid
	}
	seen := map[string]bool{}
	for _, one := range p.People {
		_, known := ParseRole(one.Role)
		who := "who " + one.Issuer + "\x00" + one.Subject
		if !strings.HasPrefix(one.Handle, personPrefix) || one.Issuer == "" || one.Subject == "" || (one.Role != "" && !known) || !validLines(one.Lines) || (one.Role != "" && len(one.Lines) > 0) || seen[one.Handle] || seen[who] {
			return storedPeople{}, invalid
		}
		seen[one.Handle], seen[who] = true, true
	}
	for _, one := range p.Retired {
		if !strings.HasPrefix(one.Handle, personPrefix) || len(one.Key) != sha256.Size || seen[one.Handle] {
			return storedPeople{}, invalid
		}
		seen[one.Handle] = true
	}
	for _, t := range p.Tokens {
		_, ok := ParseRole(t.Role)
		if t.Role == proposeRole {
			ok = t.Proposal.valid()
		} else if t.Proposal != nil {
			ok = false
		}
		if !ok || t.ID == "" || t.Name == "" || len(t.Hash) != sha256.Size || t.Expires.IsZero() || seen["id "+t.ID] || seen["name "+t.Name] || (t.Person != "" && p.person(t.Person) == nil) {
			return storedPeople{}, invalid
		}
		seen["id "+t.ID], seen["name "+t.Name] = true, true
	}
	return p, nil
}

// readPeople reads people.json in dir. A missing folder or document holds
// nothing.
func readPeople(dir string) (storedPeople, [sha256.Size]byte, error) {
	none := sha256.Sum256(nil)
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return storedPeople{}, none, nil
	}
	data, exists, err := readDocument(dir, peopleFile, maxPeopleBytes)
	if err != nil {
		return storedPeople{}, none, ErrTokensUnavailable
	}
	if !exists {
		return storedPeople{}, none, nil
	}
	p, err := parsePeople(data)
	if err != nil {
		return storedPeople{}, none, ErrTokensUnavailable
	}
	return p, sha256.Sum256(data), nil
}

// EnablePeople is startup-only: it loads the people and personal tokens kept in
// dir. A document that cannot be read is reported, accepts no token and lets
// nobody in through the provider; the local owner's password, the old API token
// and the metrics key work without it.
func (a *Authenticator) EnablePeople(dir string) error {
	if !a.Enabled() || dir == "" {
		return nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ErrTokensUnavailable
	}
	stored, digest, err := readPeople(abs)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.people = &people{dir: abs, storedPeople: stored, digest: digest, broken: err != nil, revoked: map[string]revocation{}}
	return err
}

// changePeopleLocked writes what change makes of a copy of the document, which
// must be the one that was last read or written. Callers must hold a.mu.
func (a *Authenticator) changePeopleLocked(change func(*storedPeople) error) error {
	p := a.people
	if p == nil || p.broken {
		return ErrTokensUnavailable
	}
	next := storedPeople{People: slices.Clone(p.People), Tokens: slices.Clone(p.Tokens), Retired: slices.Clone(p.Retired)}
	var refused error
	digest, err := replaceDocument(p.dir, peopleFile, maxPeopleBytes, p.digest, func() (any, error) {
		refused = change(&next)
		return next, refused
	})
	switch {
	case refused != nil:
		return refused
	case errors.Is(err, errDocumentChanged):
		// It can no longer be changed, so nothing it said may stay admitted.
		a.breakPeopleLocked()
		return ErrTokensUnavailable
	case err != nil:
		return ErrTokensUnavailable
	}
	// Published even if the directory could not be synced.
	p.storedPeople, p.digest = next, digest
	return nil
}

// breakPeopleLocked stops admitting everyone people.json admits, until Brine is
// started again. The local owner is not in it.
func (a *Authenticator) breakPeopleLocked() {
	a.people.broken = true
	for id, sess := range a.sessions {
		if sess.person != "" {
			a.endLocked(id, sess)
		}
	}
	for id := range a.people.revoked {
		a.endTokenLocked(id)
	}
}

// endTokenLocked closes what a token has open.
func (a *Authenticator) endTokenLocked(id string) {
	if live, ok := a.people.revoked[id]; ok {
		live.cancel()
		delete(a.people.revoked, id)
	}
}

// endPersonLocked stops every session and token a person has open. Their tokens
// stay, and are judged again when they are next used.
func (a *Authenticator) endPersonLocked(handle string) {
	for id, sess := range a.sessions {
		if sess.person == handle {
			a.ended[id] = endedSession{sess.user, sess.role, sess.expires}
			a.endLocked(id, sess)
		}
	}
	for _, t := range a.people.Tokens {
		if t.Person == handle {
			a.endTokenLocked(t.ID)
		}
	}
	if a.limited != nil {
		for _, t := range a.limited.Tokens {
			if t.Person == handle {
				a.endTokenLocked(t.ID)
			}
		}
	}
}

// cookieSession is the live session behind a cookie request.
func (a *Authenticator) cookieSession(r *http.Request) (*session, bool) {
	if !a.Enabled() || !CookieAuthenticated(r) {
		return nil, false
	}
	sess := a.sessionFromRequest(r)
	return sess, sess != nil
}

// FreshSignIn reports whether the person behind r's session proved who they are
// lately enough to stand in for the local password.
func (a *Authenticator) FreshSignIn(r *http.Request) bool {
	sess, ok := a.cookieSession(r)
	return ok && a.fresh(sess)
}

// fresh goes by auth_time, never by when the provider answered: a provider that
// is still signed in answers without the person.
func (a *Authenticator) fresh(sess *session) bool {
	if sess.person == "" || sess.authed.IsZero() {
		return false
	}
	age := a.now().Sub(sess.authed)
	return age < freshFor && age > -time.Minute
}

// OwnerName is the local owner's username.
func (a *Authenticator) OwnerName() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.login.user
}

// LocalOwner is who the local password, the API token and the local owner's
// personal tokens are. No provider handle can be it.
const LocalOwner = "local"

// Who is the one person ctx's request is from, however they signed in: the
// local owner or a provider handle. token is set when a bearer token sent it
// and nobody is at a browser. Work Brine does on its own is from nobody.
func Who(ctx context.Context) (who string, token, ok bool) {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	switch info.method {
	case "cookie", "none":
		who = info.person
	case "bearer":
		who, token = info.holder, true
	default:
		return "", false, false
	}
	return cmp.Or(who, LocalOwner), token, true
}

// By is Who's name for the person, or "" when ctx is from nobody.
func By(ctx context.Context) string {
	who, _, _ := Who(ctx)
	return who
}

// Person is the handle of who signed in through the provider to send r, or ""
// for the local owner and tokens.
func (a *Authenticator) Person(r *http.Request) string {
	info, _ := r.Context().Value(ctxKey{}).(requestInfo)
	return info.person
}

// confirm asks of a session what a stolen one could not give: the local owner's
// password, or proof to the provider moments ago. Attempts are counted for the
// person, or the local owner's session, so that nobody else can use them up.
func (a *Authenticator) confirm(r *http.Request, sess *session, password string) error {
	if sess.person != "" && password == "" {
		if a.fresh(sess) {
			return nil
		}
		return ErrSignInAgain
	}
	a.mu.Lock()
	login := a.login
	a.mu.Unlock()
	name := sess.user
	if sess.person != "" {
		name = login.user
	}
	select {
	case a.derivations <- struct{}{}:
		defer func() { <-a.derivations }()
	default:
		return ErrCredentialBusy
	}
	key := "session " + sess.csrf
	if sess.person != "" {
		key = "person " + sess.person
	}
	if !a.allowAttempt(key) {
		return ErrCredentialRate
	}
	if !login.verify(name, password) {
		return ErrCredentialPassword
	}
	return nil
}

// Confirm is what an owner's session is asked before turning a protection off:
// the same as making a token asks.
func (a *Authenticator) Confirm(r *http.Request, password string) error {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || sess.role != RoleOwner {
		return ErrCredentialSession
	}
	return a.confirm(r, sess, password)
}

// Tokens lists the personal tokens r's session may revoke: every one for an
// owner, otherwise the person's own.
func (a *Authenticator) Tokens(r *http.Request) ([]Token, error) {
	sess, ok := a.cookieSession(r)
	if !ok {
		return nil, ErrCredentialSession
	}
	// A held person's old token may name stacks that are not theirs any more.
	shown := func(stacks []BoundStack) []BoundStack { return stacks }
	if sess.held {
		held := a.resolve(a.linesOf(sess.person))
		shown = func(stacks []BoundStack) []BoundStack {
			return slices.DeleteFunc(stacks, func(s BoundStack) bool { return held.level(s.Ref(), s.Made) == 0 })
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return nil, ErrTokensUnavailable
	}
	out := []Token{}
	for _, t := range a.people.Tokens {
		if !mayHandle(sess, t.Person) {
			continue
		}
		role, _ := ParseRole(t.Role)
		if t.Proposal != nil {
			role = rolePropose
		}
		proposal := t.Proposal.clone()
		if proposal != nil {
			proposal.Stacks = shown(proposal.Stacks)
		}
		out = append(out, Token{ID: t.ID, Name: t.Name, Person: t.Person, Role: role, Proposal: proposal, Created: t.Created, Expires: t.Expires, Expired: !a.now().Before(t.Expires)})
	}
	if a.limited != nil {
		for _, t := range a.limited.Tokens {
			if mayHandle(sess, t.Person) {
				limit := t.Limit.clone()
				limit.Stacks = shown(limit.Stacks)
				out = append(out, Token{ID: t.ID, Name: t.Name, Person: t.Person, Limit: limit, Used: t.Used, Created: t.Created, Expires: t.Expires, Expired: !a.now().Before(t.Expires)})
			}
		}
	}
	return out, nil
}

// mayHandle reports whether a session may see and revoke the tokens of person.
func mayHandle(sess *session, person string) bool {
	return sess.role == RoleOwner || (sess.person != "" && sess.person == person)
}

// CreateToken makes a personal token and returns it. This is the only time it
// exists outside its holder. The local owner gives their password; someone who
// signed in through the provider may instead have signed in moments ago.
func (a *Authenticator) CreateToken(r *http.Request, password, name string, role Role, life time.Duration) (string, error) {
	if role < RoleViewer {
		return "", ErrTokenInput
	}
	return a.createToken(r, password, name, role, nil, life)
}

// mintedToken is a token that is not saved yet, and who asked for it.
type mintedToken struct {
	sess             *session
	name, secret, id string
	now              time.Time
}

// mintToken checks that r's session may make a token of role under that name,
// and gives it a secret.
func (a *Authenticator) mintToken(r *http.Request, password, name string, role Role, life time.Duration) (out mintedToken, err error) {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || (sess.person == "" && sess.role != RoleOwner) {
		return out, ErrCredentialSession
	}
	name = strings.TrimSpace(name)
	most := sess.role
	if sess.lined {
		// Their token is judged stack by stack when it is used.
		most = mostRole(a.linesOf(sess.person))
	}
	if !tokenName.MatchString(name) ||
		role.String() == "" || role > most || life <= 0 || life > MaxTokenLife {
		return out, ErrTokenInput
	}
	if err := a.confirm(r, sess, password); err != nil {
		return out, err
	}
	secret, err := randomSecret(32)
	if err != nil {
		return out, ErrTokensUnavailable
	}
	id, err := randomSecret(12)
	if err != nil {
		return out, ErrTokensUnavailable
	}
	return mintedToken{sess: sess, name: name, secret: TokenPrefix + secret, id: id, now: a.now().UTC()}, nil
}

func (a *Authenticator) createToken(r *http.Request, password, name string, role Role, proposal *Proposal, life time.Duration) (string, error) {
	made, err := a.mintToken(r, password, name, role, life)
	if err != nil {
		return "", err
	}
	sess, now := made.sess, made.now
	a.mu.Lock()
	defer a.mu.Unlock()
	// Revoked while the password was checked: nothing is made.
	if sess.life.Err() != nil {
		return "", ErrCredentialSession
	}
	err = a.changePeopleLocked(func(p *storedPeople) error {
		if a.tokenNamedLocked(made.name) {
			return ErrTokenInput
		}
		live, own := 0, 0
		for _, t := range p.Tokens {
			if !now.Before(t.Expires) {
				continue
			}
			live++
			if t.Person == sess.person {
				own++
			}
		}
		if live >= maxTokens || (sess.person != "" && own >= maxTokensOfPerson) {
			return ErrTokenLimit
		}
		// An expired one gives its place in the document to this one.
		for len(p.Tokens) >= maxTokens {
			at := slices.IndexFunc(p.Tokens, func(t storedToken) bool { return !now.Before(t.Expires) })
			p.Tokens = slices.Delete(p.Tokens, at, at+1)
		}
		p.Tokens = append(p.Tokens, storedToken{ID: made.id, Name: made.name, Role: role.String(), Hash: hashToken(made.secret), Created: now, Expires: now.Add(life), Person: sess.person, Proposal: proposal})
		return nil
	})
	if err != nil {
		return "", err
	}
	return made.secret, nil
}

// RevokeToken ends a personal token and everything it has open.
func (a *Authenticator) RevokeToken(r *http.Request, id string) error {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost {
		return ErrCredentialSession
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if sess.life.Err() != nil {
		return ErrCredentialSession
	}
	var err error
	if a.limited != nil && slices.ContainsFunc(a.limited.Tokens, func(t limitedToken) bool { return t.ID == id && mayHandle(sess, t.Person) }) {
		err = a.changeLimitedLocked(func(p *storedLimited) error {
			p.Tokens = slices.DeleteFunc(p.Tokens, func(t limitedToken) bool { return t.ID == id })
			return nil
		})
	} else {
		err = a.changePeopleLocked(func(p *storedPeople) error {
			// Someone else's token is, to its asker, not there.
			at := slices.IndexFunc(p.Tokens, func(t storedToken) bool { return t.ID == id && mayHandle(sess, t.Person) })
			if at < 0 {
				return ErrTokenNotFound
			}
			p.Tokens = slices.Delete(p.Tokens, at, at+1)
			return nil
		})
	}
	if err != nil {
		return err
	}
	a.endTokenLocked(id)
	return nil
}

// People lists who has signed in through the configured provider.
func (a *Authenticator) People() ([]Person, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.oidc == nil || a.people == nil || a.people.broken {
		return nil, ErrTokensUnavailable
	}
	out := []Person{}
	for _, p := range a.people.People {
		if p.Issuer != a.oidc.issuer {
			continue
		}
		role, _ := ParseRole(p.Role)
		out = append(out, Person{Handle: p.Handle, Name: p.Name, Subject: p.Subject, Email: p.Email, Verified: p.Verified, Role: role, Lines: slices.Clone(p.Lines), Disabled: p.Disabled, Seen: p.Seen})
	}
	return out, nil
}

// PersonAction is a change an owner makes in People.
type PersonAction int

const (
	DisablePerson PersonAction = iota + 1
	EnablePerson
	GiveRole         // only without provider groups
	RemoveWaiting    // someone who has no role
	RemoveAllWaiting // everyone who has no role; no handle is given
)

// waits reports that someone has no role and nothing that is theirs.
func (p *storedPeople) waits(one storedPerson) bool {
	return one.Role == "" && len(one.Lines) == 0 && !one.Disabled && !slices.ContainsFunc(p.Tokens, func(t storedToken) bool { return t.Person == one.Handle })
}

// makeRoom reports that one more person fits, one without a role if waiting is
// set. A full list drops those who waited longest and never had a role, so that
// filling it does not keep a newcomer out.
func (p *storedPeople) makeRoom(waiting bool) bool {
	for {
		count := 0
		for _, x := range p.People {
			if x.Role == "" && len(x.Lines) == 0 {
				count++
			}
		}
		if len(p.People) < maxPeople && (!waiting || count < maxWaiting) {
			return true
		}
		oldest := -1
		for i, x := range p.People {
			if !x.Had && p.waits(x) && (oldest < 0 || x.Seen.Before(p.People[oldest].Seen)) {
				oldest = i
			}
		}
		if oldest < 0 {
			return false
		}
		p.People = slices.Delete(p.People, oldest, oldest+1)
	}
}

// ListRoom is how many more people without a role the list can take, and whether
// that is few enough to say.
func (a *Authenticator) ListRoom() (free int, low bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.oidc == nil || a.people == nil || a.people.broken {
		return 0, false
	}
	waiting := 0
	for _, p := range a.people.People {
		if p.Role == "" && len(p.Lines) == 0 {
			waiting++
		}
	}
	free = max(0, min(maxWaiting-waiting, maxPeople-len(a.people.People)))
	return free, free <= lowRoom
}

// ChangePerson is an owner's change to someone who signed in through the
// provider. It takes effect at once on everything they have open. The local
// owner is not a person here, so nothing can take away their way in.
func (a *Authenticator) ChangePerson(r *http.Request, handle string, action PersonAction, role Role, password string) error {
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || sess.role != RoleOwner || a.oidc == nil {
		return ErrCredentialSession
	}
	if action == GiveRole {
		if a.oidc.groups() {
			return ErrRoleFromProvider
		}
		if role < RoleViewer || role.String() == "" {
			return ErrPersonRole
		}
		if role == RoleOwner {
			if err := a.confirm(r, sess, password); err != nil {
				return err
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if sess.life.Err() != nil {
		return ErrCredentialSession
	}
	changed := false
	err := a.changePeopleLocked(func(p *storedPeople) error {
		if action == RemoveAllWaiting {
			p.forget(p.waits)
			return nil
		}
		one := p.person(handle)
		if one == nil || one.Issuer != a.oidc.issuer {
			return ErrPersonNotFound
		}
		before := *one
		switch action {
		case DisablePerson:
			one.Disabled = true
		case EnablePerson:
			one.Disabled = false
		case GiveRole:
			// The name of one who never had a role passes to a newcomer once
			// they are dropped, so the page has to say whom it showed.
			if !one.Had && r.PostFormValue("subject") != one.Subject {
				return ErrPersonNotFound
			}
			one.Role, one.Had, one.Lines = role.String(), true, nil
		case RemoveWaiting:
			if !p.waits(*one) {
				return ErrPersonNotFound
			}
			p.forget(func(x storedPerson) bool { return x.Handle == handle })
			return nil
		default:
			return ErrPersonNotFound
		}
		changed = !reflect.DeepEqual(*one, before)
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		a.endPersonLocked(handle)
	}
	return nil
}

// personalToken finds the live personal token a bearer presented, and what it
// may do now: a person's token does no more than the person may. revoked ends
// when the token is revoked or its holder changed; expires is when it stops by
// itself.
func (a *Authenticator) personalToken(secret string) (actor, person string, role Role, proposer *Proposer, lines []Line, expires time.Time, revoked context.Context, ok bool) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return
	}
	got := hashToken(secret)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return
	}
	// Every hash is compared, so the time taken does not say which one matched.
	var found storedToken
	for _, t := range a.people.Tokens {
		if subtle.ConstantTimeCompare(got, t.Hash) == 1 {
			found = t
		}
	}
	if found.ID == "" {
		return
	}
	role, _ = ParseRole(found.Role)
	if found.Proposal != nil {
		role = rolePropose
		proposer = &Proposer{TokenID: found.ID, Token: found.Name, Maker: cmp.Or(found.Person, LocalOwner), Proposal: *found.Proposal.clone()}
	}
	holds, lines, expires, ok := a.holderLocked(found.Person, found.Expires)
	switch {
	case found.Proposal == nil:
		role = min(role, holds)
	case holds != RoleOwner:
		role = 0 // only an owner makes one, and it works while they are one
	}
	if !ok || role == 0 {
		return "", "", 0, nil, nil, expires, nil, false
	}
	return tokenActor(found.Name, found.Person), found.Person, role, proposer, lines, expires, a.liveLocked(found.ID), true
}

// tokenActor names a token in the audit log, and whose it is.
func tokenActor(name, person string) string {
	if person == "" {
		return tokenPrefix + name
	}
	return tokenPrefix + name + " (" + person + ")"
}

// holderLocked is what whoever a token belongs to may do now, "" being the local
// owner, and until when a token that ends at expires works for them. ok is false
// when it no longer does. lines are a held person's, whose role is the most any
// of them gives.
func (a *Authenticator) holderLocked(handle string, expires time.Time) (role Role, lines []Line, until time.Time, ok bool) {
	role = RoleOwner
	if handle != "" {
		holder := a.people.person(handle)
		if holder == nil || a.oidc == nil || holder.Issuer != a.oidc.issuer {
			return 0, nil, expires, false
		}
		role = holder.role()
		if role == 0 && !holder.Disabled && len(holder.Lines) > 0 {
			role, lines = mostRole(holder.Lines), slices.Clone(holder.Lines)
		}
		if seen := holder.Seen.Add(seenFor); seen.Before(expires) {
			expires = seen
		}
	}
	return role, lines, expires, role != 0 && a.now().Before(expires)
}

// liveLocked ends when the token is revoked or its holder changed.
func (a *Authenticator) liveLocked(id string) context.Context {
	live, exists := a.people.revoked[id]
	if !exists {
		live.ctx, live.cancel = context.WithCancel(context.Background())
		a.people.revoked[id] = live
	}
	return live.ctx
}

// identity is what a verified answer from the provider says about who signed in.
type identity struct {
	issuer, subject string
	preferred       string // preferred_username
	name, email     string
	verified        bool      // email_verified
	authed          time.Time // auth_time, zero when the provider does not say
}

// label is text from the provider made safe to keep and show: printable and
// bounded.
func label(text string) string { return printable(text, maxNameRunes) }

// printable is label with another length: an e-mail address cut short could be
// read as another's.
func printable(text string, limit int) string {
	text = strings.TrimSpace(strings.Map(func(c rune) rune {
		if !unicode.IsPrint(c) || c == unicode.ReplacementChar {
			return -1
		}
		return c
	}, text))
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit])
	}
	return text
}

// newHandle is a handle nobody else has, made of plain characters only, so that
// one cannot be mistaken for another in the audit log.
func newHandle(p *storedPeople, who identity, owner string) string {
	local, _, _ := strings.Cut(who.email, "@")
	base := ""
	for _, from := range []string{who.preferred, local, who.name} {
		base = strings.Trim(strings.Map(func(c rune) rune {
			switch {
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
				return c
			case c >= 'A' && c <= 'Z':
				return c + 'a' - 'A'
			}
			return '-'
		}, from), "-._")
		if base != "" {
			break
		}
	}
	if base == "" {
		base = "user"
	}
	if len(base) > maxHandle {
		base = base[:maxHandle]
	}
	handle := personPrefix + base
	for n := 2; p.person(handle) != nil || p.retired(handle) || strings.EqualFold(handle, owner); n++ {
		handle = personPrefix + base + "-" + strconv.Itoa(n)
	}
	return handle
}

// signInRefusal is why a verified identity was not let in.
type signInRefusal string

func (r signInRefusal) Error() string { return string(r) }

const (
	refusedNoGroup  signInRefusal = "no matching group"
	refusedDisabled signInRefusal = "disabled"
	refusedWaiting  signInRefusal = "waiting for a role"
	refusedFull     signInRefusal = "too many people are listed"
	refusedUnsaved  signInRefusal = "people.json cannot be used"
	refusedName     signInRefusal = "name is the local owner's"
)

// signInPerson records that who signed in and gives them a session. groups is
// whether roles come from the provider's groups, and granted the role its groups
// give them now. handle names the person even when they are refused, if they are
// listed.
func (a *Authenticator) signInPerson(who identity, groups bool, granted Role) (id, handle string, err error) {
	// Its name is filled in under the lock.
	id, sess, err := a.mintSession("", RoleViewer)
	if err != nil {
		return "", "", err
	}
	defer func() {
		if err != nil {
			sess.end()
		}
	}()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return "", "", refusedUnsaved
	}
	now := a.now().UTC()
	known := slices.IndexFunc(a.people.People, func(p storedPerson) bool {
		return p.Issuer == who.issuer && p.Subject == who.subject
	})
	var one storedPerson
	if known >= 0 {
		one = a.people.People[known]
		handle = one.Handle
	}
	var refusal error
	before := one
	switch {
	case groups && granted == 0 && len(one.Lines) == 0:
		refusal = refusedNoGroup
		if known < 0 {
			return "", "", refusal
		}
		one.Role = ""
	case one.Disabled:
		return "", handle, refusedDisabled
	default:
		one.Seen = now
		switch {
		case groups && granted != 0:
			one.Role, one.Had, one.Lines = granted.String(), true, nil
		case groups:
			one.Role = "" // their lines are what is left
		}
		one.Email, one.Verified = printable(who.email, maxEmail), who.email != "" && who.verified
		for _, text := range []string{who.name, who.preferred, who.email} {
			if one.Name = label(text); one.Name != "" {
				break
			}
		}
	}
	if known >= 0 && strings.EqualFold(one.Handle, a.login.user) {
		return "", "", refusedName
	}
	err = a.changePeopleLocked(func(p *storedPeople) error {
		if known >= 0 {
			p.People[known] = one
			return nil
		}
		// Those who have waited long make room.
		p.forget(func(x storedPerson) bool { return p.waits(x) && now.Sub(x.Seen) > waitingFor })
		if !p.makeRoom(one.Role == "") {
			return refusedFull
		}
		one.Issuer, one.Subject = who.issuer, who.subject
		key := personKey(who.issuer, who.subject)
		if at := slices.IndexFunc(p.Retired, func(r retiredPerson) bool { return bytes.Equal(r.Key, key) }); at >= 0 && !strings.EqualFold(p.Retired[at].Handle, a.login.user) {
			one.Handle, one.Had = p.Retired[at].Handle, true
			p.Retired = slices.Delete(p.Retired, at, at+1)
		} else {
			one.Handle = newHandle(p, who, a.login.user)
		}
		p.People = append(p.People, one)
		return nil
	})
	if err != nil {
		if full, ok := errors.AsType[signInRefusal](err); ok {
			return "", "", full
		}
		return "", handle, refusedUnsaved
	}
	handle = one.Handle
	if known >= 0 && before.Role != one.Role {
		a.endPersonLocked(handle)
	}
	switch {
	case refusal != nil:
		return "", handle, refusal
	case one.Role == "" && len(one.Lines) == 0:
		return "", handle, refusedWaiting
	}
	sess.user, sess.person, sess.authed = handle, handle, who.authed
	if sess.role = one.role(); sess.role == 0 {
		// Lines: the role of the one for all stacks, or held without it.
		sess.lined, sess.role = true, allRole(one.Lines)
		if sess.role == 0 {
			sess.role, sess.held = RoleViewer, true
		}
	}
	a.pruneLocked()
	a.sessions[id] = sess
	return id, handle, nil
}
