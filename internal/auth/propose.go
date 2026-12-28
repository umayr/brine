package auth

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/internal/store"
)

// A token of the role "propose" is for an agent: it reads the stacks it is
// bound to and saves drafts for them, which a person accepts and deploys. It is
// no rung of viewer, deployer and owner. rolePropose is below every one of
// them, so whatever asks for at least a role refuses it, and it is not 0, which
// stands for work Brine does on its own.
const (
	rolePropose Role = -1
	proposeRole      = "propose"
)

// proposeRoutes are the only routes such a token reaches, and nothing else
// reaches them: no session, no role's token, not the owner's API token.
var proposeRoutes = map[string]bool{
	"POST /mcp":   true,
	"GET /mcp":    true,
	"DELETE /mcp": true,

	"GET /api/agent/stacks":                    true,
	"GET /api/agent/stacks/{host}/{name}":      true,
	"GET /api/agent/stacks/{host}/{name}/logs": true,
	"POST /api/agent/check":                    true,
	"GET /api/agent/drafts":                    true,
	"POST /api/agent/drafts":                   true,
	"GET /api/agent/drafts/{id}":               true,
	"PUT /api/agent/drafts/{id}":               true,
	"DELETE /api/agent/drafts/{id}":            true,
	"POST /api/agent/drafts/{id}/plan":         true,
}

// maxBoundStacks bounds the stacks of one token.
const maxBoundStacks = 50

// BoundStack is a stack a token is for. Made is when it was made, which tells it
// from another of the same ID, and Name what it was called when the token was.
type BoundStack struct {
	ID   store.StackID `json:"id,omitempty"`
	Name string        `json:"name"`
	Made time.Time     `json:"made"`
}

// Ref is the stack's ID. A token made before stacks had IDs has only the name,
// which is the ID.
func (s BoundStack) Ref() store.StackID { return cmp.Or(s.ID, store.StackID(s.Name)) }

// Proposal is what a token of the role "propose" may do.
type Proposal struct {
	Stacks []BoundStack `json:"stacks,omitempty"`
	Logs   bool         `json:"logs,omitempty"`       // read the containers' logs
	Values bool         `json:"values,omitempty"`     // read the values of the stacks' variables
	New    bool         `json:"new_stacks,omitempty"` // propose stacks that do not exist
}

func (p *Proposal) clone() *Proposal {
	if p == nil {
		return nil
	}
	out := *p
	out.Stacks = slices.Clone(p.Stacks)
	return &out
}

func (p *Proposal) valid() bool {
	return p != nil && (len(p.Stacks) > 0 || p.New) && validStacks(p.Stacks)
}

func validStacks(stacks []BoundStack) bool {
	if len(stacks) > maxBoundStacks {
		return false
	}
	seen := map[store.StackID]bool{}
	for _, s := range stacks {
		if store.ValidateStackName(s.Name) != nil || store.ValidateStackID(s.Ref()) != nil || s.Made.IsZero() || seen[s.Ref()] {
			return false
		}
		seen[s.Ref()] = true
	}
	return true
}

// Covers reports whether the token is bound to this very stack.
func (p Proposal) Covers(id store.StackID, made time.Time) bool { return covers(p.Stacks, id, made) }

func covers(stacks []BoundStack, id store.StackID, made time.Time) bool {
	return !made.IsZero() && slices.ContainsFunc(stacks, func(s BoundStack) bool { return s.Ref() == id && s.Made.Equal(made) })
}

// Proposer is the token behind a request that proposes changes.
type Proposer struct {
	TokenID, Token string
	// Maker is who made the token, as [Who] names people.
	Maker string
	Proposal
}

// ProposerOf is who proposes with ctx's request. Anyone else, with more rights
// or fewer, is not one.
func ProposerOf(ctx context.Context) (Proposer, bool) {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	if info.role != rolePropose || info.proposer == nil {
		return Proposer{}, false
	}
	return *info.proposer, true
}

// proposing reports whether r asks for one of the routes that only a token
// which proposes changes reaches.
func (a *Authenticator) proposing(r *http.Request) bool {
	route, ok := a.route(r)
	return ok && proposeRoutes[route]
}

// permitsProposal reports whether a token that proposes reaches the route r asks
// for. A stack that is part of the address must be one of the token's; that it
// is the same stack as then is checked where it is read, as is every stack
// named by a draft or in a body.
func (a *Authenticator) permitsProposal(r *http.Request, p *Proposer) bool {
	if !a.proposing(r) {
		return false
	}
	host, name, inPath := a.routeStack(r)
	return !inPath || a.listed(p.Stacks, host, name)
}

// listed reports whether the stack that has the host and name is one of stacks.
// Where the host has no such stack, the name they were listed by counts, and
// reading says that there is none.
func (a *Authenticator) listed(stacks []BoundStack, host, name string) bool {
	if a.stackNamed == nil {
		return false
	}
	// One that cannot be read still has its ID, and reading says what is wrong.
	id, _, err := a.stackNamed(host, name)
	if errors.Is(err, store.ErrStackNotFound) {
		return slices.ContainsFunc(stacks, func(s BoundStack) bool { return s.Name == name })
	}
	return id != "" && slices.ContainsFunc(stacks, func(s BoundStack) bool { return s.Ref() == id })
}

// CreateProposeToken makes a token that only proposes changes, as CreateToken
// makes one of a role. Only an owner may.
func (a *Authenticator) CreateProposeToken(r *http.Request, password, name string, proposal Proposal, life time.Duration) (string, error) {
	if sess, ok := a.cookieSession(r); !ok || sess.role != RoleOwner {
		return "", ErrCredentialSession
	}
	if !proposal.valid() {
		return "", ErrProposal
	}
	return a.createToken(r, password, name, rolePropose, proposal.clone(), life)
}
