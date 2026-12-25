package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ManagedFields struct {
	Username, Password, APIToken bool
}

// CredentialFields returns ownership flags only, never credential values.
func (a *Authenticator) CredentialFields() ManagedFields {
	if a == nil || a.management == nil {
		return ManagedFields{}
	}
	return a.management.fields
}

// HasMetricsKey reports whether a metrics key is active.
func (a *Authenticator) HasMetricsKey() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.metricsHash) != 0
}

type credentialManagement struct {
	dir       string
	fields    ManagedFields
	digest    [sha256.Size]byte // protected by Authenticator.mu
	uncertain bool              // refuse another write after a failed durability check
}

type CredentialAction string

const (
	UpdateSignIn       CredentialAction = "update"
	RegenerateAPIToken CredentialAction = "regenerate"
	CreateMetricsKey   CredentialAction = "create_metrics_key" // replaces any earlier key
	RevokeMetricsKey   CredentialAction = "revoke_metrics_key"
)

type CredentialChange struct {
	Action          CredentialAction `json:"action"`
	CurrentPassword string           `json:"current_password"`
	Username        *string          `json:"username,omitempty"`
	NewPassword     string           `json:"new_password,omitempty"`
}

type CredentialResult struct {
	SignedOut           bool   `json:"signed_out,omitempty"`
	Token               string `json:"token,omitempty"` // a new API token or metrics key, shown this once
	DurabilityUncertain bool   `json:"durability_uncertain,omitempty"`
}

var (
	ErrCredentialSession     = errors.New("a current browser session is required")
	ErrCredentialManaged     = errors.New("credential is managed by deployment")
	ErrCredentialInput       = errors.New("invalid credential change")
	ErrCredentialNoChange    = errors.New("nothing to change")
	ErrCredentialPassword    = errors.New("current password is incorrect")
	ErrCredentialRate        = errors.New("too many attempts; try again later")
	ErrCredentialBusy        = errors.New("credential verification is busy; try again later")
	ErrCredentialChanged     = errors.New("credentials changed; reload the page and try again")
	ErrCredentialUnavailable = errors.New("credential file is unavailable or changed outside Brine; inspect it before retrying")
	errCredentialDurability  = errors.New("credentials published, but directory sync failed")
	errLoginChanged          = errors.New("login changed before session creation")
)

func validNewPassword(p string) bool {
	return utf8.ValidString(p) && len(p) <= 1024 && utf8.RuneCountInString(p) >= 15 && strings.TrimSpace(p) != "" && !strings.ContainsRune(p, 0)
}

// ManageCredentials is only available to a live cookie session admitted by
// auth middleware (including CSRF). Verification shares the login work budget.
func (a *Authenticator) ManageCredentials(r *http.Request, change CredentialChange) (CredentialResult, error) {
	var result CredentialResult
	if !a.Enabled() || !CookieAuthenticated(r) || r.Method != http.MethodPost {
		return result, ErrCredentialSession
	}
	m := a.management
	if m == nil {
		return result, ErrCredentialManaged
	}
	if change.CurrentPassword == "" {
		return result, ErrCredentialInput
	}
	if change.Action != UpdateSignIn && (change.Username != nil || change.NewPassword != "") {
		return result, ErrCredentialInput
	}
	switch change.Action {
	case UpdateSignIn:
		if (change.Username != nil && !m.fields.Username) || (change.NewPassword != "" && !m.fields.Password) || (!m.fields.Username && !m.fields.Password) {
			return result, ErrCredentialManaged
		}
		if change.Username != nil {
			user := *change.Username
			if user == "" || len(user) > 128 || user != strings.TrimSpace(user) || strings.ContainsFunc(user, unicode.IsControl) || reservedName(user) {
				return result, ErrCredentialInput
			}
		}
		if p := change.NewPassword; p != "" && !validNewPassword(p) {
			return result, ErrCredentialInput
		}
	case RegenerateAPIToken:
		if !m.fields.APIToken {
			return result, ErrCredentialManaged
		}
	case CreateMetricsKey, RevokeMetricsKey:
	default:
		return result, ErrCredentialInput
	}

	cookie, err := r.Cookie(SessionCookie)
	if err != nil {
		return result, ErrCredentialSession
	}
	a.mu.Lock()
	sess := a.sessions[cookie.Value]
	validSession := sess != nil && a.now().Before(sess.expires) && r.Context().Err() == nil &&
		subtle.ConstantTimeCompare([]byte(a.CSRFFor(r)), []byte(sess.csrf)) == 1
	login := a.login
	digest := m.digest
	a.mu.Unlock()
	if !validSession {
		return result, ErrCredentialSession
	}

	next := login
	if change.Username != nil {
		next.user = *change.Username
	}
	passwordChanged := change.NewPassword != "" && change.NewPassword != change.CurrentPassword
	if err := func() error {
		select {
		case a.derivations <- struct{}{}:
			defer func() { <-a.derivations }()
		default:
			return ErrCredentialBusy
		}
		if !a.allowAttempt(clientNetwork(r)) {
			return ErrCredentialRate
		}
		// The local owner's password, whichever owner gives it.
		name := sess.user
		if sess.person != "" {
			name = login.user
		}
		if !login.verify(name, change.CurrentPassword) {
			return ErrCredentialPassword
		}
		if change.Action == UpdateSignIn {
			if !passwordChanged && next.user == login.user {
				return ErrCredentialNoChange
			}
			if passwordChanged {
				var err error
				if next.passwordHash, err = hashPassword(change.NewPassword); err != nil {
					return ErrCredentialUnavailable
				}
			}
		}
		return nil
	}(); err != nil {
		return result, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessions[cookie.Value] != sess || !a.now().Before(sess.expires) || r.Context().Err() != nil {
		return result, ErrCredentialSession
	}
	if a.login.revision != login.revision || m.digest != digest {
		return result, ErrCredentialChanged
	}
	token, key := a.tokenHash, a.metricsHash
	if err := m.rewrite(func(stored *storedCredentials) error {
		switch change.Action {
		case RegenerateAPIToken, CreateMetricsKey:
			var err error
			if result.Token, err = randomSecret(32); err != nil {
				return ErrCredentialUnavailable
			}
			if change.Action == RegenerateAPIToken {
				token = hashToken(result.Token)
				stored.APIToken = token
			} else {
				key = hashToken(result.Token)
				stored.MetricsKey = key
			}
		case RevokeMetricsKey:
			if stored.MetricsKey == nil {
				return ErrCredentialNoChange
			}
			stored.MetricsKey, key = nil, nil
		case UpdateSignIn:
			// Preserve shadowed fields, including any file-backed fallback an
			// operator will get if they remove a startup override later.
			if change.Username != nil {
				stored.User = next.user
			}
			if passwordChanged {
				stored.Password = next.passwordHash
			}
			// A new sign-in ends what the old one issued.
			stored.MetricsKey, key = nil, nil
		}
		return nil
	}); err != nil {
		return CredentialResult{}, err
	}
	result.DurabilityUncertain = m.uncertain
	a.tokenHash, a.metricsHash = token, key
	if change.Action == UpdateSignIn {
		next.revision++
		a.login = next
		for id, session := range a.sessions {
			a.endLocked(id, session)
		}
		result.SignedOut = true
	}
	return result, nil
}

// rewrite changes credentials.json as last read or written here.
// Authenticator.mu is held.
func (m *credentialManagement) rewrite(change func(*storedCredentials) error) error {
	if m.uncertain {
		return ErrCredentialUnavailable
	}
	state, err := lockCredentialState(m.dir, false)
	if err != nil {
		return ErrCredentialUnavailable
	}
	defer state.close()
	data, exists, err := state.read()
	if err != nil || !exists || sha256.Sum256(data) != m.digest {
		return ErrCredentialUnavailable
	}
	stored, err := parseCredentials(data)
	if err != nil {
		return ErrCredentialUnavailable
	}
	if err := change(&stored); err != nil {
		return err
	}
	if data, err = encodeCredentials(stored); err != nil {
		return ErrCredentialUnavailable
	}
	err = state.write(data)
	if err != nil && !errors.Is(err, errCredentialDurability) {
		return ErrCredentialUnavailable
	}
	// Rename is the publication point. Match the published value in memory
	// even if directory fsync failed; report uncertain durability, not rollback.
	m.digest = sha256.Sum256(data)
	m.uncertain = err != nil
	return nil
}

// rehash stores login's password, just found right, with today's iterations.
// A failure leaves the old hash, which goes on working.
func (a *Authenticator) rehash(login loginCredential, password string) {
	hash, err := hashPassword(password)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.management == nil || a.login.revision != login.revision {
		return
	}
	if err := a.management.rewrite(func(stored *storedCredentials) error {
		stored.Password = hash
		return nil
	}); err != nil {
		log.Printf("the password's hash could not be renewed, so the old one stays: %v", err)
		return
	}
	a.login.passwordHash = hash
}
