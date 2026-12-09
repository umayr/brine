package auth

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/umayr/brine/internal/store"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Member records use stable IDs. A later invitation with the same login cannot
// revive an old session. Pending invitations are never login credentials.
type memberRecord struct {
	Recovery     *memberRecovery `json:"recovery,omitempty"`
	ID           string          `json:"id"`
	Login        string          `json:"login"`
	Role         string          `json:"role"`
	Stacks       []string        `json:"stacks"`
	InviteHash   []byte          `json:"invite_hash,omitempty"`
	InviteExpiry time.Time       `json:"invite_expiry,omitempty"`
	Salt         []byte          `json:"salt,omitempty"`
	Verifier     []byte          `json:"verifier,omitempty"`
}
type memberDirectory struct {
	Version int            `json:"version"`
	Members []memberRecord `json:"members"`
}

var memberName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
var errMemberDenied = errors.New("member operation not admitted")

func validMemberGrant(role string, stacks []string) bool {
	if role == "admin" {
		return len(stacks) == 0
	}
	if role != "viewer" && role != "operator" || len(stacks) == 0 || len(stacks) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, s := range stacks {
		if seen[s] || store.ValidateStackName(s) != nil {
			return false
		}
		seen[s] = true
	}
	return true
}
func readMembers(s *credentialState) (memberDirectory, error) {
	s.selectMembers()
	b, exists, e := s.read()
	if e != nil {
		return memberDirectory{}, ErrCredentialUnavailable
	}
	if !exists {
		return memberDirectory{Version: 1, Members: []memberRecord{}}, nil
	}
	var d memberDirectory
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.Version != 1 || d.Members == nil || len(d.Members) > 64 {
		return memberDirectory{}, ErrCredentialUnavailable
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, m := range d.Members {
		pending := len(m.InviteHash) == sha256.Size && !m.InviteExpiry.IsZero() && len(m.Verifier) == 0 && len(m.Salt) == 0
		active := len(m.InviteHash) == 0 && m.InviteExpiry.IsZero() && len(m.Verifier) == passwordKeyLength && len(m.Salt) == 16
		if !m.Recovery.valid(active) || (!pending && !active) || len(m.ID) != 22 || ids[m.ID] || !memberName.MatchString(m.Login) || names[m.Login] || !validMemberGrant(m.Role, m.Stacks) {
			return memberDirectory{}, ErrCredentialUnavailable
		}
		ids[m.ID], names[m.Login] = true, true
	}
	return d, nil
}
func (d *memberDirectory) save(s *credentialState) error {
	b, e := json.Marshal(d)
	if e != nil || len(b) > 64*1024 {
		return ErrCredentialUnavailable
	}
	return s.write(b)
}
func (d *memberDirectory) invite(login, owner, role string, stacks []string, now time.Time) (string, error) {
	if !memberName.MatchString(login) || strings.EqualFold(login, owner) || !validMemberGrant(role, stacks) {
		return "", errMemberDenied
	}
	keep := make([]memberRecord, 0, len(d.Members)+1)
	for _, m := range d.Members {
		if len(m.InviteHash) > 0 && !now.Before(m.InviteExpiry) {
			continue
		}
		if m.Login == login {
			return "", errMemberDenied
		}
		keep = append(keep, m)
	}
	if len(keep) >= 64 {
		return "", errMemberDenied
	}
	id, e := randomSecret(16)
	if e != nil {
		return "", e
	}
	secret, e := randomSecret(32)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256([]byte(secret))
	d.Members = append(keep, memberRecord{ID: id, Login: login, Role: role, Stacks: append([]string(nil), stacks...), InviteHash: h[:], InviteExpiry: now.Add(24 * time.Hour).UTC()})
	return secret, nil
}

// Caller holds the directory lock from read through save. Never issue a session
// until publication succeeds; on unknown durability require an ordinary login.
func (d *memberDirectory) accept(login, secret, password string, now time.Time) error {
	if len(secret) != 43 || !utf8.ValidString(password) || len(password) > 1024 || utf8.RuneCountInString(password) < 15 || strings.TrimSpace(password) == "" || strings.ContainsRune(password, 0) {
		return errMemberDenied
	}
	h := sha256.Sum256([]byte(secret))
	for i := range d.Members {
		m := &d.Members[i]
		if m.Login != login || !now.Before(m.InviteExpiry) || subtle.ConstantTimeCompare(h[:], m.InviteHash) != 1 {
			continue
		}
		c := loginCredential{user: login}
		if e := c.setPassword(password); e != nil {
			return e
		}
		m.Salt, m.Verifier = c.salt, c.passKey
		m.InviteHash = nil
		m.InviteExpiry = time.Time{}
		return nil
	}
	return errMemberDenied
}
