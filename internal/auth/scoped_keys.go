package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const scopedPrefix = "brk1_"
const maxScopedKeys = 64

type KeySummary struct {
	Subject *MemberKeySubject `json:"subject,omitempty"`
	ID      string            `json:"id"`
	Scopes  []string          `json:"scopes"`
	Expires time.Time         `json:"expires,omitzero"`
	// NoExpiry is the owner's explicit choice, for a metrics key only; such a
	// key has no Expires.
	NoExpiry bool `json:"no_expiry,omitempty"`
}

const maxKeyDays = 90

// onlyMetrics reports a grant that may have no end date: a scraper has nobody
// to renew its key, and the key opens one read-only page.
func onlyMetrics(subject *MemberKeySubject, scopes []string) bool {
	return subject == nil && len(scopes) == 1 && scopes[0] == metricsScope
}

// validKeyLifetime is what may be asked for when a key is created.
func validKeyLifetime(c CredentialChange) bool {
	if c.NoExpiry {
		return c.TTLDays == 0 && onlyMetrics(c.Subject, c.Scopes)
	}
	return c.TTLDays >= 1 && c.TTLDays <= maxKeyDays
}

// validExpiry is what a stored key may say: an end date, or none where allowed.
func (k KeySummary) validExpiry() bool {
	if k.NoExpiry {
		return k.Expires.IsZero() && onlyMetrics(k.Subject, k.Scopes)
	}
	return !k.Expires.IsZero()
}

func (k KeySummary) expired(now time.Time) bool { return !k.NoExpiry && !now.Before(k.Expires) }

type storedKey struct {
	KeySummary
	Hash         string `json:"hash"`
	OwnerBinding string `json:"owner_binding"`
}
type keyring struct {
	Version int         `json:"version"`
	Keys    []storedKey `json:"keys"`
}

// metricsScope reads GET /metrics. It is only ever a key's one scope, so that
// a scraper's key opens nothing else.
const metricsScope = "metrics:read"

func validScopes(scopes []string) bool {
	if len(scopes) == 1 && scopes[0] == metricsScope {
		return true
	}
	if len(scopes) < 1 || len(scopes) > 2 {
		return false
	}
	seen := map[string]bool{}
	for _, s := range scopes {
		if (s != "stacks:list" && s != "recipes:list") || seen[s] {
			return false
		}
		seen[s] = true
	}
	return true
}
func readKeyring(s *credentialState) (keyring, error) {
	s.selectAPIKeys()
	b, exists, e := s.read()
	if e != nil {
		return keyring{}, ErrCredentialUnavailable
	}
	if !exists {
		return keyring{Version: 1, Keys: []storedKey{}}, nil
	}
	var ring keyring
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&ring) != nil || d.Decode(new(any)) != io.EOF || ring.Version != 1 || ring.Keys == nil || len(ring.Keys) > maxScopedKeys {
		return keyring{}, ErrCredentialUnavailable
	}
	ids, hashes := map[string]bool{}, map[string]bool{}
	for _, k := range ring.Keys {
		_, e1 := hex.DecodeString(k.Hash)
		_, e2 := hex.DecodeString(k.OwnerBinding)
		if k.ID == "" || len(k.Hash) != 64 || len(k.OwnerBinding) != 64 || e1 != nil || e2 != nil || ids[k.ID] || hashes[k.Hash] || !validKeyGrant(k.Subject, k.Scopes) || !k.validExpiry() {
			return keyring{}, ErrCredentialUnavailable
		}
		ids[k.ID], hashes[k.Hash] = true, true
	}
	return ring, nil
}
func scopedHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}
func keyManagementAction(a CredentialAction) bool {
	return a == CreateScopedKey || a == ListScopedKeys || a == RevokeScopedKey
}

// Caller holds the authenticator mutex and validated the live owner, reauthentication,
// and on-disk credentials digest under the directory lock. Only hashes reach disk.
func (a *Authenticator) manageKey(s *credentialState, c CredentialChange) (CredentialResult, error) {
	var result CredentialResult
	if c.Subject != nil {
		ok, e := c.Subject.active(s)
		if e != nil {
			return result, e
		}
		if !ok {
			return result, ErrCredentialInput
		}
	}
	ring, e := readKeyring(s)
	if e != nil {
		return result, e
	}
	binding := hex.EncodeToString(a.management.digest[:])
	now := a.now()
	active := make([]storedKey, 0, len(ring.Keys))
	removed := false
	for _, k := range ring.Keys {
		if k.OwnerBinding != binding || k.expired(now) {
			continue
		}
		if c.Action == RevokeScopedKey && k.ID == c.KeyID {
			removed = true
			continue
		}
		active = append(active, k)
	}
	switch c.Action {
	case ListScopedKeys:
		summaries := make([]KeySummary, 0, len(active))
		for _, k := range active {
			summaries = append(summaries, k.KeySummary)
		}
		result.Keys = &summaries
		return result, nil
	case RevokeScopedKey:
		if !removed {
			return result, ErrCredentialNoChange
		}
	case CreateScopedKey:
		if len(active) >= maxScopedKeys {
			return result, ErrCredentialInput
		}
		secret, e := randomSecret(32)
		if e != nil {
			return result, ErrCredentialUnavailable
		}
		id, e := randomSecret(12)
		if e != nil {
			return result, ErrCredentialUnavailable
		}
		scopes := append([]string(nil), c.Scopes...)
		sort.Strings(scopes)
		summary := KeySummary{Subject: c.Subject, ID: id, Scopes: scopes, NoExpiry: c.NoExpiry}
		if !c.NoExpiry {
			summary.Expires = now.UTC().Add(time.Duration(c.TTLDays) * 24 * time.Hour)
		}
		result.Key = &summary
		result.Token = scopedPrefix + secret
		active = append(active, storedKey{KeySummary: summary, Hash: scopedHash(result.Token), OwnerBinding: binding})
	default:
		return result, ErrCredentialInput
	}
	ring.Keys = active
	data, e := json.Marshal(ring)
	if e != nil || len(data) > 64*1024 {
		return CredentialResult{}, ErrCredentialUnavailable
	}
	if e = s.write(data); e != nil {
		if !errors.Is(e, errCredentialDurability) {
			return CredentialResult{}, ErrCredentialUnavailable
		}
		result.DurabilityUncertain = true
		a.management.uncertain = true
	}
	return result, nil
}
func (a *Authenticator) scopedIdentity(token string, r *http.Request) (id string, status int) {
	if len(token) != len(scopedPrefix)+43 {
		return "", http.StatusUnauthorized
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.management
	if m == nil || m.fields != (ManagedFields{true, true, true}) {
		return "", http.StatusUnauthorized
	}
	if m.uncertain {
		return "", http.StatusServiceUnavailable
	}
	s, e := lockCredentialState(m.dir, false)
	if e != nil {
		return "", http.StatusServiceUnavailable
	}
	defer s.close()
	data, exists, e := s.read()
	if e != nil || !exists || sha256.Sum256(data) != m.digest {
		return "", http.StatusServiceUnavailable
	}
	ring, e := readKeyring(s)
	if e != nil {
		return "", http.StatusServiceUnavailable
	}
	want := scopedHash(token)
	binding := hex.EncodeToString(m.digest[:])
	for _, k := range ring.Keys {
		if k.Hash != want || k.OwnerBinding != binding || k.expired(a.now()) {
			continue
		}
		if k.Subject != nil {
			ok, err := k.Subject.active(s)
			if err != nil {
				return "", http.StatusServiceUnavailable
			}
			if !ok {
				return "", http.StatusUnauthorized
			}
			if r.Method == http.MethodGet && r.URL.RawPath == "" && !r.URL.ForceQuery && r.URL.RawQuery == "" && r.URL.Path == k.Subject.path() {
				return "key:" + k.ID, http.StatusOK
			}
			return "key:" + k.ID, http.StatusForbidden // the id is reported for refusal auditing only
		}
		if r.Method == http.MethodGet && r.URL.RawPath == "" && r.URL.RawQuery == "" {
			path := strings.TrimSuffix(r.URL.Path, "/")
			for _, scope := range k.Scopes {
				if (scope == "stacks:list" && path == "/api/stacks") || (scope == "recipes:list" && path == "/api/recipes") || (scope == metricsScope && r.URL.Path == "/metrics") {
					return "key:" + k.ID, http.StatusOK
				}
			}
		}
		return "key:" + k.ID, http.StatusForbidden
	}
	return "", http.StatusUnauthorized
}
