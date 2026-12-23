package auth

import (
	"bytes"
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
	"unicode"
)

// people.json holds the personal API tokens, as hashes. It is apart from
// credentials.json, which an older Brine still reads whole.
const peopleFile = "people.json"

const (
	// TokenPrefix starts every personal token.
	TokenPrefix = "brt_"
	// MaxTokenLife is the longest a personal token lasts.
	MaxTokenLife = 366 * 24 * time.Hour
	// maxTokens keeps the document well within what Brine reads.
	maxTokens = 100
)

var (
	ErrTokensUnavailable = errors.New("people.json is damaged, unreadable or changed outside Brine; inspect it and restart Brine")
	ErrTokenInput        = errors.New("a token needs an unused name of up to 64 characters, a role and an end date within a year")
	ErrTokenLimit        = errors.New("there are too many tokens; revoke one first")
	ErrTokenNotFound     = errors.New("that token no longer exists")
)

type storedPeople struct {
	Tokens []storedToken `json:"tokens"`
}

type storedToken struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Role    string    `json:"role"`
	Hash    []byte    `json:"token_hash"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`
}

// Token is what may be shown of a personal token.
type Token struct {
	ID, Name         string
	Role             Role
	Created, Expires time.Time
	Expired          bool
}

// people is the live copy of people.json. Authenticator.mu guards it.
type people struct {
	dir    string
	tokens []storedToken
	digest [sha256.Size]byte // of the document, or of nothing when there is none
	// broken: the document could not be read, so no token is accepted and it is
	// never written.
	broken bool
	// revoked ends what a token has open, by token ID.
	revoked map[string]revocation
}

type revocation struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func parsePeople(data []byte) (storedPeople, error) {
	var p storedPeople
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || len(p.Tokens) > maxTokens {
		return storedPeople{}, errors.New("invalid people document")
	}
	seen := map[string]bool{}
	for _, t := range p.Tokens {
		if _, ok := ParseRole(t.Role); !ok || t.ID == "" || t.Name == "" || len(t.Hash) != sha256.Size || t.Expires.IsZero() || seen["id "+t.ID] || seen["name "+t.Name] {
			return storedPeople{}, errors.New("invalid people document")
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
	state, err := lockCredentialState(dir, false)
	if err != nil {
		return storedPeople{}, none, ErrTokensUnavailable
	}
	defer state.close()
	state.name = peopleFile
	data, exists, err := state.read()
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

// EnablePeople is startup-only: it loads the personal tokens kept in dir. A
// document that cannot be read is reported and accepts no token; the owner's
// password, the old API token and the metrics key work without it.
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
	a.people = &people{dir: abs, tokens: stored.Tokens, digest: digest, broken: err != nil, revoked: map[string]revocation{}}
	return err
}

// Tokens lists the personal tokens.
func (a *Authenticator) Tokens() ([]Token, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.people == nil || a.people.broken {
		return nil, ErrTokensUnavailable
	}
	out := make([]Token, 0, len(a.people.tokens))
	for _, t := range a.people.tokens {
		role, _ := ParseRole(t.Role)
		out = append(out, Token{ID: t.ID, Name: t.Name, Role: role, Created: t.Created, Expires: t.Expires, Expired: !a.now().Before(t.Expires)})
	}
	return out, nil
}

// ownerSession is the live cookie session of an owner behind a change to the
// tokens.
func (a *Authenticator) ownerSession(r *http.Request) (*session, bool) {
	if !a.Enabled() || !CookieAuthenticated(r) || !IsOwner(r) || r.Method != http.MethodPost {
		return nil, false
	}
	cookie, err := r.Cookie(SessionCookie)
	if err != nil {
		return nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	sess := a.sessions[cookie.Value]
	return sess, sess != nil && a.now().Before(sess.expires)
}

// CreateToken makes a personal token for an owner who gives their password, and
// returns it. This is the only time it exists outside its holder.
func (a *Authenticator) CreateToken(r *http.Request, password, name string, role Role, life time.Duration) (string, error) {
	sess, ok := a.ownerSession(r)
	if !ok {
		return "", ErrCredentialSession
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.ContainsFunc(name, func(c rune) bool { return !unicode.IsPrint(c) }) ||
		role.String() == "" || role > sess.role || life <= 0 || life > MaxTokenLife {
		return "", ErrTokenInput
	}
	a.mu.Lock()
	login := a.login
	a.mu.Unlock()
	select {
	case a.derivations <- struct{}{}:
	default:
		return "", ErrCredentialBusy
	}
	valid := a.allowAttempt(clientIP(r))
	if !valid {
		<-a.derivations
		return "", ErrCredentialRate
	}
	valid = login.verify(sess.user, password)
	<-a.derivations
	if !valid {
		return "", ErrCredentialPassword
	}
	secret, err := randomSecret(32)
	if err != nil {
		return "", ErrTokensUnavailable
	}
	id, err := randomSecret(12)
	if err != nil {
		return "", ErrTokensUnavailable
	}
	secret = TokenPrefix + secret
	now := a.now().UTC()
	err = a.changeTokens(func(tokens []storedToken) ([]storedToken, error) {
		if slices.ContainsFunc(tokens, func(t storedToken) bool { return t.Name == name }) {
			return nil, ErrTokenInput
		}
		if len(tokens) >= maxTokens {
			return nil, ErrTokenLimit
		}
		return append(slices.Clone(tokens), storedToken{ID: id, Name: name, Role: role.String(), Hash: hashToken(secret), Created: now, Expires: now.Add(life)}), nil
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// RevokeToken ends a personal token and everything it has open.
func (a *Authenticator) RevokeToken(r *http.Request, id string) error {
	if _, ok := a.ownerSession(r); !ok {
		return ErrCredentialSession
	}
	err := a.changeTokens(func(tokens []storedToken) ([]storedToken, error) {
		at := slices.IndexFunc(tokens, func(t storedToken) bool { return t.ID == id })
		if at < 0 {
			return nil, ErrTokenNotFound
		}
		return slices.Delete(slices.Clone(tokens), at, at+1), nil
	})
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if live, ok := a.people.revoked[id]; ok {
		live.cancel()
		delete(a.people.revoked, id)
	}
	return nil
}

// changeTokens writes the tokens change returns. The document must be the one
// that was last read or written.
func (a *Authenticator) changeTokens(change func([]storedToken) ([]storedToken, error)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.people
	if p == nil || p.broken {
		return ErrTokensUnavailable
	}
	state, err := lockCredentialState(p.dir, false)
	if err != nil {
		return ErrTokensUnavailable
	}
	defer state.close()
	state.name = peopleFile
	data, exists, err := state.read()
	if err != nil {
		return ErrTokensUnavailable
	}
	if !exists {
		data = nil
	}
	if sha256.Sum256(data) != p.digest {
		return ErrTokensUnavailable
	}
	tokens, err := change(p.tokens)
	if err != nil {
		return err
	}
	data, err = json.MarshalIndent(storedPeople{Tokens: tokens}, "", "  ")
	if err != nil {
		return ErrTokensUnavailable
	}
	data = append(data, '\n')
	err = state.write(data)
	if err != nil && !errors.Is(err, errCredentialDurability) {
		return ErrTokensUnavailable
	}
	// Published even if the directory could not be synced.
	p.tokens, p.digest = tokens, sha256.Sum256(data)
	return nil
}

// personalToken finds the live personal token a bearer presented. done ends when
// the token does: at its end date or when it is revoked.
func (a *Authenticator) personalToken(secret string) (name string, role Role, expires time.Time, revoked context.Context, ok bool) {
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
	for _, t := range a.people.tokens {
		if subtle.ConstantTimeCompare(got, t.Hash) == 1 {
			found = t
		}
	}
	if found.ID == "" || !a.now().Before(found.Expires) {
		return
	}
	live, exists := a.people.revoked[found.ID]
	if !exists {
		live.ctx, live.cancel = context.WithCancel(context.Background())
		a.people.revoked[found.ID] = live
	}
	role, _ = ParseRole(found.Role)
	return found.Name, role, found.Expires, live.ctx, true
}
