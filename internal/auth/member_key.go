package auth

import (
	"github.com/umayr/brine/internal/store"
	"net/http"
	"net/url"
)

// MemberKeySubject attenuates an owner-issued key to one member and one
// stack; neither changing the login nor reusing it transfers the grant.
type MemberKeySubject struct {
	MemberID string `json:"member_id"`
	Stack    string `json:"stack"`
}

func validKeyGrant(subject *MemberKeySubject, scopes []string) bool {
	if subject == nil {
		return validScopes(scopes)
	}
	return len(subject.MemberID) == 22 && store.ValidateStackName(subject.Stack) == nil && len(scopes) == 1 && scopes[0] == "containers:list"
}
func (s MemberKeySubject) path() string { return "/api/stacks/" + s.Stack + "/containers" }

// Read while holding the same credential directory lock as the keyring.
func (s MemberKeySubject) active(state *credentialState) (bool, error) {
	members, e := readMembers(state)
	if e != nil {
		return false, e
	}
	for _, m := range members.Members {
		if m.ID == s.MemberID && len(m.Verifier) != 0 {
			return m.permits(&http.Request{Method: http.MethodGet, URL: &url.URL{Path: s.path()}}), nil
		}
	}
	return false, nil
}
