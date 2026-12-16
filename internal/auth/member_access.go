package auth

import (
	"crypto/sha256"
	"errors"
	"github.com/umayr/brine/internal/store"
	"html/template"
	"net/http"
	"strings"
)

var ErrMemberOperationActive = errors.New("member operation in progress; member not removed, retry after completion")

type MemberGrant struct {
	Login  string   `json:"login"`
	Role   string   `json:"role"`
	Stacks []string `json:"stacks,omitempty"`
}
type MemberSummary struct {
	ID string `json:"id"`
	MemberGrant
	Pending bool `json:"pending"`
}

func (m memberRecord) summary() MemberSummary {
	return MemberSummary{m.ID, MemberGrant{m.Login, m.Role, m.Stacks}, len(m.InviteHash) != 0}
}

// openMembersLocked requires a.mu. Verify the owner file still matches this
// process before using the independently locked member directory.
func (a *Authenticator) openMembersLocked() (*credentialState, memberDirectory, error) {
	var d memberDirectory
	m := a.management
	if m == nil || m.uncertain || m.fields != (ManagedFields{true, true, true}) {
		return nil, d, ErrCredentialManaged
	}
	s, e := lockCredentialState(m.dir, false)
	if e != nil {
		return nil, d, ErrCredentialUnavailable
	}
	b, exists, e := s.read()
	if e != nil || !exists || sha256.Sum256(b) != m.digest {
		s.close()
		return nil, d, ErrCredentialUnavailable
	}
	d, e = readMembers(s)
	if e != nil {
		s.close()
		return nil, d, e
	}
	return s, d, nil
}
func (a *Authenticator) lookupMemberLocked(login string) (memberRecord, bool) {
	if strings.EqualFold(login, a.login.user) {
		return memberRecord{}, false
	}
	s, d, e := a.openMembersLocked()
	if e != nil {
		return memberRecord{}, false
	}
	defer s.close()
	for _, m := range d.Members {
		if m.Login == login && len(m.Verifier) != 0 {
			return m, true
		}
	}
	return memberRecord{}, false
}
func (a *Authenticator) manageMember(s *credentialState, c CredentialChange) (CredentialResult, error) {
	var result CredentialResult
	d, e := readMembers(s)
	if e != nil {
		return result, e
	}
	switch c.Action {
	case "list_members":
		summaries := make([]MemberSummary, 0, len(d.Members))
		for _, m := range d.Members {
			summaries = append(summaries, m.summary())
		}
		result.Members = &summaries
		return result, nil
	case "invite_member":
		token, e := d.invite(c.Member.Login, a.login.user, c.Member.Role, c.Member.Stacks, a.now())
		if e != nil {
			return result, ErrCredentialInput
		}
		result.InviteToken = token
	case "remove_member":
		if a.memberWrites[c.MemberID] != 0 {
			return result, ErrMemberOperationActive
		}
		found := false
		for i, m := range d.Members {
			if m.ID == c.MemberID {
				d.Members = append(d.Members[:i], d.Members[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return result, ErrCredentialNoChange
		}
	default:
		return result, ErrCredentialInput
	}
	if e = d.save(s); e != nil {
		if !errors.Is(e, errCredentialDurability) {
			return CredentialResult{}, e
		}
		result.DurabilityUncertain = true
		a.management.uncertain = true
	}
	if c.Action == "remove_member" {
		for id, session := range a.sessions {
			if session.memberID == c.MemberID {
				delete(a.sessions, id)
				close(session.done)
			}
		}
	}
	return result, nil
}
func (m memberRecord) permits(r *http.Request) bool {
	if r.URL.RawPath != "" || r.URL.RawQuery != "" {
		return false
	}
	if r.URL.Path == "/logout" {
		return r.Method == http.MethodPost
	}
	if r.URL.Path == "/api/stacks" && m.Role == "admin" {
		return r.Method == http.MethodGet
	}
	parts := strings.Split(r.URL.Path, "/")
	if len(parts) != 5 || parts[1] != "api" || parts[2] != "stacks" || store.ValidateStackName(parts[3]) != nil {
		return false
	}
	granted := m.Role == "admin"
	for _, stack := range m.Stacks {
		granted = granted || stack == parts[3]
	}
	if !granted {
		return false
	}
	if parts[4] == "containers" {
		return r.Method == http.MethodGet
	}
	return (m.Role == "operator" || m.Role == "admin") && r.Method == http.MethodPost && (parts[4] == "start" || parts[4] == "stop" || parts[4] == "restart")
}

var memberPage = template.Must(template.New("member").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>My stacks — Brine</title></head><body><main><h1>My stacks</h1><p>{{.M.Login}} · {{.M.Role}}</p>{{if eq .M.Role "admin"}}<a href="/api/stacks">Stack inventory</a>{{end}}<ul>{{range .M.Stacks}}<li><a href="/api/stacks/{{.}}/containers">{{.}}</a></li>{{end}}</ul>{{if .Recovery}}<section><h2>Recovery mailbox</h2>{{if .Verified}}Mailbox verified.{{else}}<form method="post" action="/member/recovery"><input type="hidden" name="_csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="enroll"><label>Recovery email <input name="address" type="email" required></label><label>Current password <input type="password" name="password" autocomplete="current-password" required></label><button>Send verification code</button></form><form method="post" action="/member/recovery"><input type="hidden" name="_csrf" value="{{.CSRF}}"><input type="hidden" name="action" value="confirm"><label>Mailbox verification code <input name="code" type="password" required></label><button>Confirm mailbox</button></form>{{end}}</section>{{end}}<form method="post" action="/logout"><input type="hidden" name="_csrf" value="{{.CSRF}}"><button>Sign out</button></form></main></body></html>`))

func (a *Authenticator) serveMember(w http.ResponseWriter, r *http.Request, sess *session, next http.Handler) {
	a.mu.Lock()
	m, ok := a.lookupMemberLocked(sess.user)
	ok = ok && m.ID == sess.memberID && sha256.Sum256(m.Salt) == sess.memberEpoch
	// Register mutation admission under the same lock as member removal. No
	// credential or storage lock is held across a downstream operation.
	if ok && r.Method == http.MethodPost && r.URL.Path != "/logout" && m.permits(r) {
		if a.memberWrites == nil {
			a.memberWrites = make(map[string]int)
		}
		a.memberWrites[m.ID]++
		defer func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.memberWrites[m.ID]--
			if a.memberWrites[m.ID] == 0 {
				delete(a.memberWrites, m.ID)
			}
		}()
	}
	a.mu.Unlock()
	if ok {
		noteIdentity(r.Context(), "member", m.Login)
	}
	if !ok {
		http.Error(w, "member access unavailable", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if a.recovery != nil && r.Method == "POST" && r.URL.Path == "/member/recovery" && r.URL.RawQuery == "" && r.URL.RawPath == "" {
		a.enrollMailbox(w, r, sess, m)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/" && r.URL.RawQuery == "" && r.URL.RawPath == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = memberPage.Execute(w, struct {
			M                  MemberSummary
			CSRF               string
			Recovery, Verified bool
		}{m.summary(), sess.csrf, a.recovery != nil, m.Recovery != nil && m.Recovery.Verified})
		return
	}
	if !m.permits(r) {
		http.Error(w, "not permitted for this member", 403)
		return
	}
	next.ServeHTTP(w, r.WithContext(withInfo(r.Context(), requestInfo{method: "member", user: m.Login, csrf: sess.csrf})))
}
