package web

import (
	"context"
	"net/http"

	"github.com/umayr/brine/internal/auth"
)

// may is what the signed-in account's role lets a page offer. The routes refuse
// the rest themselves; a page also leaves it out. The zero value leaves nothing
// out: a page drawn without an account, as when a handler or template is used
// directly, is the whole page.
type may struct {
	belowDeployer, belowOwner bool
	// edits is set on the pages of a stack that the person may edit without
	// being an owner.
	edits bool
	// ctx is the request's, which says what pages are closed to a held person.
	ctx context.Context
}

// CanRun is whether to offer what a deployer does.
func (m may) CanRun() bool { return !m.belowDeployer }

// CanOwn is whether to offer what only an owner does.
func (m may) CanOwn() bool { return !m.belowOwner }

// CanEdit is whether to offer what changes this stack's variables and, unless it
// is from Git, its files: an owner's, and an Edit line's for its stacks.
func (m may) CanEdit() bool { return !m.belowOwner || m.edits }

// Opens is whether to link to address, or to offer what sends to it.
func (m may) Opens(address string) bool { return m.ctx == nil || auth.Opens(m.ctx, address) }

func mayOfContext(ctx context.Context) may {
	role, ok := auth.ContextRole(ctx)
	return may{belowDeployer: ok && role < auth.RoleDeployer, belowOwner: ok && role < auth.RoleOwner, edits: auth.Edits(ctx), ctx: ctx}
}

func mayOf(r *http.Request) may { return mayOfContext(r.Context()) }
