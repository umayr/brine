package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/umayr/brine/internal/recoverymail"
)

// An enrollment challenge never doubles as a reset grant. No member is
// recoverable until a confirmation has been published under the file lock.
type memberRecovery struct {
	Address  string    `json:"address"`
	Verified bool      `json:"verified"`
	Hash     []byte    `json:"challenge_hash,omitempty"`
	Expires  time.Time `json:"expires,omitempty"`
}

func (r *memberRecovery) valid(active bool) bool {
	if r == nil {
		return true
	}
	if !active || !recoverymail.ValidMailbox(r.Address) {
		return false
	}
	if len(r.Hash) == 0 {
		return r.Verified && r.Expires.IsZero()
	}
	return len(r.Hash) == sha256.Size && !r.Expires.IsZero()
}
func challengeDigest(id, address, purpose, code string) []byte {
	h := sha256.Sum256([]byte(id + "\x00" + address + "\x00" + purpose + "\x00" + code))
	return h[:]
}
func (m *memberRecord) issueChallenge(address, purpose string, now time.Time) (string, error) {
	if len(m.Verifier) != passwordKeyLength || !recoverymail.ValidMailbox(address) {
		return "", errMemberDenied
	}
	r := m.Recovery
	switch purpose {
	case "enroll":
		if r != nil && r.Verified {
			return "", errMemberDenied
		}
	case "reset":
		if r == nil || !r.Verified || address != r.Address {
			return "", errMemberDenied
		}
	default:
		return "", errMemberDenied
	}
	// A repeated public request cannot invalidate a code already in transit.
	if r != nil && len(r.Hash) > 0 && now.Before(r.Expires) {
		return "", errMemberDenied
	}
	code, e := randomSecret(32)
	if e != nil {
		return "", e
	}
	m.Recovery = &memberRecovery{Address: address, Verified: purpose == "reset", Hash: challengeDigest(m.ID, address, purpose, code), Expires: now.Add(10 * time.Minute).UTC()}
	return code, nil
}
func (m *memberRecord) matchesChallenge(purpose, code string, now time.Time) bool {
	r := m.Recovery
	return r != nil && len(code) == 43 && now.Before(r.Expires) && subtle.ConstantTimeCompare(r.Hash, challengeDigest(m.ID, r.Address, purpose, code)) == 1
}
func (m *memberRecord) confirmMailbox(code string, now time.Time) error {
	if !m.matchesChallenge("enroll", code, now) || m.Recovery.Verified {
		return errMemberDenied
	}
	m.Recovery = &memberRecovery{Address: m.Recovery.Address, Verified: true}
	return nil
}

// sendReset accepts no recipient or code from the requester. Persist first,
// release both locks, then submit once. On ambiguous delivery the challenge
// remains valid until expiry; never issue a replacement automatically.
func (a *Authenticator) sendReset(ctx context.Context, login string, sender interface {
	Send(context.Context, string, string) error
}) error {
	if sender == nil || ctx.Err() != nil {
		return errMemberDenied
	}
	var address, code string
	err := func() error {
		a.mu.Lock()
		defer a.mu.Unlock()
		s, d, e := a.openMembersLocked()
		if e != nil {
			return e
		}
		defer s.close()
		for i := range d.Members {
			m := &d.Members[i]
			if m.Login != login || m.Recovery == nil || !m.Recovery.Verified {
				continue
			}
			address = m.Recovery.Address
			code, e = m.issueChallenge(address, "reset", a.now())
			if e != nil {
				return e
			}
			e = d.save(s)
			if errors.Is(e, errCredentialDurability) {
				a.management.uncertain = true
			}
			return e
		}
		return errMemberDenied
	}()
	if err != nil {
		return err
	}
	return sender.Send(ctx, address, code)
}

// resetMember is an internal mutation only. Its caller must bound request and
// derivation rates and never supply a recipient. Publication consumes the code
// and changes the verifier together. The normal login path checks the verifier
// again when establishing a session.
func (a *Authenticator) resetMember(login, code, password string) error {
	if !validNewPassword(password) {
		return errMemberDenied
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, d, e := a.openMembersLocked()
	if e != nil {
		return e
	}
	defer s.close()
	for i := range d.Members {
		m := &d.Members[i]
		if m.Login != login || m.Recovery == nil || !m.Recovery.Verified || !m.matchesChallenge("reset", code, a.now()) {
			continue
		}
		if a.memberWrites[m.ID] != 0 {
			return ErrMemberOperationActive
		}
		c := loginCredential{user: login}
		if e = c.setPassword(password); e != nil {
			return e
		}
		m.Salt, m.Verifier = c.salt, c.passKey
		m.Recovery = &memberRecovery{Address: m.Recovery.Address, Verified: true}
		e = d.save(s)
		if errors.Is(e, errCredentialDurability) {
			a.management.uncertain = true
		}
		// Invalidate cached sessions even on ambiguous publication. Never return a
		// usable new session here; the member must perform an ordinary login.
		for id, sess := range a.sessions {
			if sess.memberID == m.ID {
				delete(a.sessions, id)
				close(sess.done)
			}
		}
		if e != nil {
			return e
		}
		return nil
	}
	return errMemberDenied
}
