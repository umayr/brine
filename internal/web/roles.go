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
type may struct{ belowDeployer, belowOwner bool }

// CanRun is whether to offer what a deployer does.
func (m may) CanRun() bool { return !m.belowDeployer }

// CanOwn is whether to offer what only an owner does.
func (m may) CanOwn() bool { return !m.belowOwner }

func mayOfContext(ctx context.Context) may {
	role, ok := auth.ContextRole(ctx)
	return may{belowDeployer: ok && role < auth.RoleDeployer, belowOwner: ok && role < auth.RoleOwner}
}

func mayOf(r *http.Request) may { return mayOfContext(r.Context()) }

func (p *pageData) setMay(m may) { p.may = m }
