package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// factors.json holds the second factors of the local login. It is apart from
// credentials.json, which an older Brine still reads whole.
const factorsFile = "factors.json"

const (
	maxFactors        = 10
	maxFactorsBytes   = 64 << 10
	recoveryCodeCount = 10
	recoveryCodeBytes = 10

	// addingLife is how long a factor that was begun waits for its proof, and
	// challengeLife how long a passkey may take to answer.
	addingLife    = 10 * time.Minute
	challengeLife = 5 * time.Minute

	// Of all wrong one-time codes together, wherever they come from, only so
	// many are looked at in a window: six digits can be guessed. A passkey and
	// a recovery code cannot, so they still let the owner in meanwhile.
	maxWrongCodes   = 10
	wrongCodeWindow = time.Hour
)

var (
	ErrFactorsUnavailable = errors.New("factors.json is damaged, unreadable or changed outside Brine; Brine's log says what to do")
	ErrFactorWrong        = errors.New("that did not match; a one-time code works once, so wait for the next one")
	ErrFactorRate         = errors.New("too many wrong one-time codes; use a passkey or a recovery code, or try again in an hour")
	ErrFactorInput        = errors.New("invalid change to the second factors")
	ErrFactorLimit        = errors.New("there are ten factors already; remove one first")
	ErrFactorNeeded       = errors.New("the local login must have a second factor; turn that off first, or add another")
	ErrFactorAgain        = errors.New("this took too long or the factors changed meanwhile; start again")
	ErrFactorNotFound     = errors.New("that factor no longer exists")
)

type storedFactors struct {
	// Required is that the local login must have a factor.
	Required bool           `json:"required,omitempty"`
	Factors  []storedFactor `json:"factors,omitempty"`
	// Recovery are the hashes of the recovery codes not used yet.
	Recovery [][]byte `json:"recovery_hashes,omitempty"`
}

// storedFactor is one-time codes if it has a Secret, else a passkey.
type storedFactor struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Added time.Time `json:"added"`

	Secret []byte `json:"totp_secret,omitempty"`
	Step   int64  `json:"totp_last_step,omitempty"` // of the last code used

	Credential []byte `json:"passkey_id,omitempty"`
	PublicKey  []byte `json:"passkey_public_key,omitempty"`
	Host       string `json:"passkey_host,omitempty"`
}

// factors is the live copy of factors.json. Authenticator.mu guards it.
type factors struct {
	dir string
	storedFactors
	digest [sha256.Size]byte
	// off: there are none, and the folder cannot keep any. broken: there may be
	// some, but not which, so nobody signs in with the local password.
	off, broken bool

	wrong      int
	wrongReset time.Time
}

// Factor is what may be shown of a second factor. Host is a passkey's.
type Factor struct {
	ID, Name, Host string
	Added          time.Time
}

// FactorState is what Settings shows. Kept is false where the data folder
// cannot hold factors.
type FactorState struct {
	Kept, Unreadable, Required bool
	Factors                    []Factor
	RecoveryLeft               int
}

func parseFactors(data []byte) (storedFactors, error) {
	invalid := errors.New("invalid factors document")
	var f storedFactors
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.Decode(new(any)) != io.EOF || len(f.Factors) > maxFactors || (len(f.Factors) == 0 && len(f.Recovery) > 0) {
		return storedFactors{}, invalid
	}
	seen := map[string]bool{}
	for _, one := range f.Factors {
		codes := len(one.Secret) == totpBytes && one.Credential == nil && one.PublicKey == nil
		passkey := one.Secret == nil && len(one.Credential) > 0 && one.Host != "" && passkeyKey(one.PublicKey) != nil
		if one.ID == "" || seen[one.ID] || (!codes && !passkey) {
			return storedFactors{}, invalid
		}
		seen[one.ID] = true
	}
	for _, hash := range f.Recovery {
		if len(hash) != sha256.Size {
			return storedFactors{}, invalid
		}
	}
	return f, nil
}

// EnableFactors is startup-only: it loads the second factors kept in dir. With
// a document that cannot be read nobody signs in with the local password; the
// provider and the tokens work without it.
func (a *Authenticator) EnableFactors(dir string) error {
	if !a.Enabled() || dir == "" {
		return nil
	}
	f := &factors{digest: sha256.Sum256(nil)}
	a.factors = f
	var err error
	if f.dir, err = filepath.Abs(dir); err != nil {
		f.broken = true
		return ErrFactorsUnavailable
	}
	data, exists, err := readDocument(f.dir, factorsFile, maxFactorsBytes)
	if err != nil {
		// A folder that keeps no secrets has none to ask for.
		_, statErr := os.Lstat(filepath.Join(f.dir, factorsFile))
		f.off = errors.Is(statErr, fs.ErrNotExist)
		f.broken = !f.off
		if f.off {
			log.Printf("no second factor can be added: the data folder %s must belong to the user Brine runs as, with mode 0700, and nobody else may write to a folder above it", f.dir)
		}
	} else if exists {
		f.storedFactors, err = parseFactors(data)
		f.broken, f.digest = err != nil, sha256.Sum256(data)
	}
	if f.broken {
		return ErrFactorsUnavailable
	}
	return nil
}

// RemoveStoredFactors removes the second factors and recovery codes kept in
// dir, also from a damaged document, and keeps whether one is required. It is
// offline: the caller must stop Brine first.
func RemoveStoredFactors(dir string) (found, required bool, err error) {
	data, exists, err := readDocument(dir, factorsFile, maxFactorsBytes)
	if err != nil {
		return false, false, ErrFactorsUnavailable
	}
	stored, err := parseFactors(data)
	if err != nil {
		// What was required is not known, so it is.
		stored.Required = true
	}
	if !exists || (err == nil && len(stored.Factors) == 0) {
		return false, false, nil
	}
	_, err = replaceDocument(dir, factorsFile, maxFactorsBytes, sha256.Sum256(data), func() (any, error) {
		return storedFactors{Required: stored.Required}, nil
	})
	if err != nil {
		return false, false, ErrFactorsUnavailable
	}
	return true, stored.Required, nil
}

// changeFactorsLocked writes what change makes of a copy of the document, which
// must be the one that was last read or written. Callers must hold a.mu.
func (a *Authenticator) changeFactorsLocked(change func(*storedFactors)) error {
	f := a.factors
	next := storedFactors{Required: f.Required, Factors: slices.Clone(f.Factors), Recovery: slices.Clone(f.Recovery)}
	digest, err := replaceDocument(f.dir, factorsFile, maxFactorsBytes, f.digest, func() (any, error) {
		change(&next)
		return next, nil
	})
	if errors.Is(err, errDocumentChanged) {
		f.broken = true
		err = errors.New("it was changed outside Brine, so nobody can sign in with the local password until Brine is restarted")
	}
	if err != nil {
		log.Printf("%s could not be saved: %v", filepath.Join(f.dir, factorsFile), err)
		return ErrFactorsUnavailable
	}
	f.storedFactors, f.digest = next, digest
	return nil
}

// Factors is the state of the local login's second factors.
func (a *Authenticator) Factors() FactorState {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.factors
	if f == nil || f.off {
		return FactorState{}
	}
	out := FactorState{Kept: true, Unreadable: f.broken, Required: f.Required, RecoveryLeft: len(f.Recovery)}
	for _, one := range f.Factors {
		out.Factors = append(out.Factors, Factor{ID: one.ID, Name: one.Name, Host: one.Host, Added: one.Added})
	}
	return out
}

func (a *Authenticator) factorsBroken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.factors != nil && a.factors.broken
}

// mustAddFactor reports that sess is a local login without the second factor
// it must have, which reaches only the page that adds one.
func (a *Authenticator) mustAddFactor(sess *session) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return sess.person == "" && a.factors != nil && a.factors.Required && len(a.factors.Factors) == 0
}

// PasskeyRef names a passkey to a browser.
type PasskeyRef struct {
	ID   []byte `json:"id"`
	Host string `json:"host"`
}

func (f *factors) passkeys() []PasskeyRef {
	out := []PasskeyRef{}
	for _, one := range f.Factors {
		if one.Secret == nil {
			out = append(out, PasskeyRef{ID: one.Credential, Host: one.Host})
		}
	}
	return out
}

// useFactorLocked checks what was given against the factors there are, and uses
// up what works once. how names what was given, for the audit log. Callers must
// hold a.mu.
func (a *Authenticator) useFactorLocked(r *http.Request, challenge []byte, code string, passkey *Assertion) (how string, err error) {
	f := a.factors
	if f == nil || f.broken || f.off {
		return "second factor", ErrFactorsUnavailable
	}
	if passkey != nil {
		for _, one := range f.Factors {
			if one.Secret == nil && bytes.Equal(one.Credential, passkey.ID) && passkey.proves(one.PublicKey, one.Host, challenge, a.addresses(r)) {
				return "passkey", nil
			}
		}
		return "passkey", ErrFactorWrong
	}
	code = strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(code))
	if len(code) != totpDigits {
		hash, at := hashToken(code), -1
		for i, one := range f.Recovery {
			if subtle.ConstantTimeCompare(hash, one) == 1 {
				at = i
			}
		}
		if at < 0 {
			return "recovery code", ErrFactorWrong
		}
		return "recovery code", a.changeFactorsLocked(func(s *storedFactors) { s.Recovery = slices.Delete(s.Recovery, at, at+1) })
	}
	now := a.now()
	if !now.Before(f.wrongReset) {
		f.wrong, f.wrongReset = 0, now.Add(wrongCodeWindow)
	}
	if f.wrong >= maxWrongCodes {
		return "one-time code", ErrFactorRate
	}
	for i, one := range f.Factors {
		if one.Secret == nil {
			continue
		}
		if step, ok := totpStep(one.Secret, code, now, one.Step); ok {
			return "one-time code", a.changeFactorsLocked(func(s *storedFactors) { s.Factors[i].Step = step })
		}
	}
	f.wrong++
	return "one-time code", ErrFactorWrong
}

// newRecoveryCodes makes the codes to show once, and the hashes to keep. They
// are long and random, so the hash needs no salt or stretching.
func newRecoveryCodes() (codes []string, hashes [][]byte, err error) {
	for range recoveryCodeCount {
		raw, err := randomBytes(recoveryCodeBytes)
		if err != nil {
			return nil, nil, err
		}
		code := strings.ToLower(base32.StdEncoding.EncodeToString(raw))
		hashes = append(hashes, hashToken(code))
		codes = append(codes, code[:4]+"-"+code[4:8]+"-"+code[8:12]+"-"+code[12:])
	}
	return codes, hashes, nil
}

func randomBytes(n int) ([]byte, error) {
	out := make([]byte, n)
	_, err := rand.Read(out)
	return out, err
}

// addingFactor is a factor begun by a session and not proved yet.
type addingFactor struct {
	first     bool // there was none when it was begun
	secret    []byte
	challenge []byte // for a passkey
	host      string
	expires   time.Time
}

// challenge is what a passkey is asked to sign, once.
type challenge struct {
	text    []byte
	expires time.Time
}

type FactorAction string

const (
	AskPasskey     FactorAction = "challenge" // a challenge to confirm one of the others with
	AddCodes       FactorAction = "add_codes"
	AddPasskey     FactorAction = "add_passkey"
	ProveFactor    FactorAction = "prove" // of the one being added: only then does it count
	RemoveFactor   FactorAction = "remove"
	NewRecovery    FactorAction = "recovery"
	RequireFactor  FactorAction = "require"
	OptionalFactor FactorAction = "optional"
)

// FactorChange is a change to the second factors, confirmed by one of them, or
// by the password while there is none.
type FactorChange struct {
	Action   FactorAction `json:"action"`
	Password string       `json:"password,omitempty"`
	Code     string       `json:"code,omitempty"`
	Passkey  *Assertion   `json:"passkey,omitempty"`

	ID        string `json:"id,omitempty"`         // of the factor to remove
	Name      string `json:"name,omitempty"`       // of the factor being added
	PublicKey []byte `json:"public_key,omitempty"` // of the passkey being added
}

// FactorResult is what the page needs next. Secret, QR and Recovery are shown
// this once.
type FactorResult struct {
	Secret    string       `json:"secret,omitempty"`
	QR        string       `json:"qr,omitempty"`
	Challenge []byte       `json:"challenge,omitempty"`
	Passkeys  []PasskeyRef `json:"passkeys,omitempty"`
	Host      string       `json:"host,omitempty"`
	User      string       `json:"user,omitempty"`
	Handle    []byte       `json:"handle,omitempty"` // names the account to the passkey's keeper
	Recovery  []string     `json:"recovery,omitempty"`
	SignedOut bool         `json:"signed_out,omitempty"`
}

// ManageFactors is for a browser session of the local login only. what says
// what was asked and how it was confirmed, for the audit log.
func (a *Authenticator) ManageFactors(r *http.Request, c FactorChange) (result FactorResult, what string, err error) {
	what = map[FactorAction]string{
		AskPasskey: "ask for a passkey", AddCodes: "begin adding one-time codes", AddPasskey: "begin adding a passkey", ProveFactor: "add",
		RemoveFactor: "remove", NewRecovery: "new recovery codes", RequireFactor: "require a factor", OptionalFactor: "stop requiring a factor",
	}[c.Action]
	sess, ok := a.cookieSession(r)
	if !ok || r.Method != http.MethodPost || sess.person != "" || sess.role != RoleOwner {
		return result, what, ErrCredentialSession
	}
	if what == "" {
		return result, "unknown change", ErrFactorInput
	}
	state := a.Factors()
	if !state.Kept || state.Unreadable {
		return result, what, ErrFactorsUnavailable
	}
	first := len(state.Factors) == 0
	switch {
	case c.Action == AskPasskey:
	case c.Action != ProveFactor && first:
		if err := a.confirm(r, sess, c.Password); err != nil {
			return result, what, err
		}
	case !a.allow(&a.factorTries, "session "+sess.csrf):
		return result, what, ErrCredentialRate
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.factors
	if sess.life.Err() != nil {
		return result, what, ErrCredentialSession
	}
	if first != (len(f.Factors) == 0) {
		return result, what, ErrFactorAgain
	}
	at := slices.IndexFunc(f.Factors, func(one storedFactor) bool { return one.ID == c.ID })
	switch {
	case c.Action == RemoveFactor && at < 0:
		return result, what, ErrFactorNotFound
	case c.Action == NewRecovery && first:
		return result, what, ErrFactorInput
	case f.Required && (c.Action == OptionalFactor && first || c.Action == RemoveFactor && len(f.Factors) == 1):
		return result, what, ErrFactorNeeded
	case len(f.Factors) >= maxFactors && (c.Action == AddCodes || c.Action == AddPasskey):
		return result, what, ErrFactorLimit
	}
	if c.Action == RemoveFactor {
		what += " " + f.Factors[at].Name
	}
	if !first && c.Action != AskPasskey && c.Action != ProveFactor {
		asked := sess.challenge
		sess.challenge = challenge{}
		if !a.now().Before(asked.expires) {
			asked.text = nil
		}
		how, err := a.useFactorLocked(r, asked.text, c.Code, c.Passkey)
		what += ", by " + how
		if err != nil {
			return result, what, err
		}
	}

	switch c.Action {
	case AskPasskey:
		if result.Challenge, err = randomBytes(32); err != nil {
			return result, what, ErrFactorsUnavailable
		}
		sess.challenge = challenge{result.Challenge, a.now().Add(challengeLife)}
		result.Passkeys = f.passkeys()
	case AddCodes, AddPasskey:
		err = a.beginFactorLocked(r, sess, c.Action, &result)
	case ProveFactor:
		var name string
		name, err = a.addFactorLocked(r, sess, c, &result)
		what += " " + name
	case RemoveFactor:
		err = a.changeFactorsLocked(func(s *storedFactors) {
			if s.Factors = slices.Delete(s.Factors, at, at+1); len(s.Factors) == 0 {
				s.Recovery = nil
			}
		})
	case NewRecovery:
		codes, hashes, codesErr := newRecoveryCodes()
		if codesErr != nil {
			return result, what, ErrFactorsUnavailable
		}
		if err = a.changeFactorsLocked(func(s *storedFactors) { s.Recovery = hashes }); err == nil {
			result.Recovery = codes
		}
	case RequireFactor, OptionalFactor:
		err = a.changeFactorsLocked(func(s *storedFactors) { s.Required = c.Action == RequireFactor })
		// Those without one have to sign in again, to the page that adds one.
		if err == nil && c.Action == RequireFactor && first {
			a.endLocalLocked(nil)
			result.SignedOut = true
		}
	}
	return result, what, err
}

// endLocalLocked ends the sessions of the local login, except one.
func (a *Authenticator) endLocalLocked(except *session) {
	for id, sess := range a.sessions {
		if sess.person == "" && sess != except {
			a.endLocked(id, sess)
		}
	}
}

func (a *Authenticator) beginFactorLocked(r *http.Request, sess *session, kind FactorAction, result *FactorResult) error {
	adding := &addingFactor{first: len(a.factors.Factors) == 0, expires: a.now().Add(addingLife)}
	var err error
	if kind == AddCodes {
		if adding.secret, err = randomBytes(totpBytes); err != nil {
			return ErrFactorsUnavailable
		}
		result.Secret = totpText(adding.secret)
		if result.QR, err = qrSVG(totpURI(adding.secret, sess.user)); err != nil {
			return ErrFactorsUnavailable
		}
	} else {
		if adding.host = a.passkeyHost(r); adding.host == "" {
			return ErrFactorInput
		}
		if adding.challenge, err = randomBytes(32); err != nil {
			return ErrFactorsUnavailable
		}
		if result.Handle, err = randomBytes(16); err != nil {
			return ErrFactorsUnavailable
		}
		result.Challenge, result.Host, result.User, result.Passkeys = adding.challenge, adding.host, sess.user, a.factors.passkeys()
	}
	sess.adding = adding
	return nil
}

// addFactorLocked saves the factor a session began, once it is proved to work,
// and returns its name.
func (a *Authenticator) addFactorLocked(r *http.Request, sess *session, c FactorChange, result *FactorResult) (string, error) {
	adding := sess.adding
	if adding == nil || !a.now().Before(adding.expires) || adding.first != (len(a.factors.Factors) == 0) || len(a.factors.Factors) >= maxFactors {
		return "a factor", ErrFactorAgain
	}
	id, err := randomSecret(12)
	if err != nil {
		return "a factor", ErrFactorsUnavailable
	}
	one := storedFactor{ID: id, Name: label(c.Name), Added: a.now().UTC(), Secret: adding.secret}
	if adding.secret != nil {
		if one.Name == "" {
			one.Name = "One-time codes"
		}
		step, ok := totpStep(adding.secret, strings.ReplaceAll(c.Code, " ", ""), a.now(), 0)
		if !ok {
			return one.Name, ErrFactorWrong
		}
		one.Step = step
	} else {
		if one.Name == "" {
			one.Name = "Passkey"
		}
		if c.Passkey == nil || len(c.Passkey.ID) == 0 || !c.Passkey.proves(c.PublicKey, adding.host, adding.challenge, a.addresses(r)) ||
			slices.ContainsFunc(a.factors.Factors, func(f storedFactor) bool { return bytes.Equal(f.Credential, c.Passkey.ID) }) {
			return one.Name, ErrFactorWrong
		}
		one.Credential, one.PublicKey, one.Host = c.Passkey.ID, c.PublicKey, adding.host
	}
	var codes []string
	var hashes [][]byte
	if adding.first {
		if codes, hashes, err = newRecoveryCodes(); err != nil {
			return one.Name, ErrFactorsUnavailable
		}
	}
	err = a.changeFactorsLocked(func(s *storedFactors) {
		s.Factors = append(s.Factors, one)
		if adding.first {
			s.Recovery = hashes
		}
	})
	if err != nil {
		return one.Name, err
	}
	sess.adding = nil
	if adding.first {
		result.Recovery = codes
		a.endLocalLocked(sess)
	}
	return one.Name, nil
}
