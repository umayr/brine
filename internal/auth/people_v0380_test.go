package auth

// The reader of people.json that v0.38.0 has, apart from today's so that a
// change to that one cannot hide a file the old one refuses. Never edit it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

type storedPeopleV0380 struct {
	People  []storedPersonV0380  `json:"people,omitempty"`
	Tokens  []storedTokenV0380   `json:"tokens"`
	Retired []retiredPersonV0380 `json:"retired,omitempty"`
}

type retiredPersonV0380 struct {
	Handle string `json:"handle"`
	Key    []byte `json:"key"`
}

type storedPersonV0380 struct {
	Handle   string    `json:"handle"`
	Issuer   string    `json:"issuer"`
	Subject  string    `json:"sub"`
	Name     string    `json:"name,omitempty"`
	Email    string    `json:"email,omitempty"`
	Verified bool      `json:"email_verified,omitempty"`
	Role     string    `json:"role,omitempty"`
	Had      bool      `json:"had,omitempty"`
	Disabled bool      `json:"disabled,omitempty"`
	Seen     time.Time `json:"seen"`
}

type storedTokenV0380 struct {
	ID       string         `json:"id"`
	Name     string         `json:"name"`
	Role     string         `json:"role"`
	Hash     []byte         `json:"token_hash"`
	Created  time.Time      `json:"created"`
	Expires  time.Time      `json:"expires"`
	Person   string         `json:"person,omitempty"`
	Proposal *proposalV0380 `json:"proposal,omitempty"`
}

type boundStackV0380 struct {
	Name string    `json:"name"`
	Made time.Time `json:"made"`
}

type proposalV0380 struct {
	Stacks []boundStackV0380 `json:"stacks,omitempty"`
	Logs   bool              `json:"logs,omitempty"`
	Values bool              `json:"values,omitempty"`
	New    bool              `json:"new_stacks,omitempty"`
}

func parsePeopleV0380(data []byte) (storedPeopleV0380, error) {
	invalid := errors.New("invalid people document")
	var p storedPeopleV0380
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF || len(p.Tokens) > 100 || len(p.People) > 200 || len(p.Retired) > 2000 {
		return storedPeopleV0380{}, invalid
	}
	roles := map[string]bool{"viewer": true, "deployer": true, "owner": true}
	seen := map[string]bool{}
	for _, one := range p.People {
		who := "who " + one.Issuer + "\x00" + one.Subject
		if !strings.HasPrefix(one.Handle, "sso:") || one.Issuer == "" || one.Subject == "" || (one.Role != "" && !roles[one.Role]) || seen[one.Handle] || seen[who] {
			return storedPeopleV0380{}, invalid
		}
		seen[one.Handle], seen[who] = true, true
	}
	for _, one := range p.Retired {
		if !strings.HasPrefix(one.Handle, "sso:") || len(one.Key) != sha256.Size || seen[one.Handle] {
			return storedPeopleV0380{}, invalid
		}
		seen[one.Handle] = true
	}
	for _, t := range p.Tokens {
		if (t.Role == "propose") != (t.Proposal != nil) || (t.Proposal == nil && !roles[t.Role]) || t.ID == "" || t.Name == "" || len(t.Hash) != sha256.Size ||
			t.Expires.IsZero() || seen["id "+t.ID] || seen["name "+t.Name] || (t.Person != "" && !seen[t.Person]) {
			return storedPeopleV0380{}, invalid
		}
		seen["id "+t.ID], seen["name "+t.Name] = true, true
	}
	return p, nil
}
