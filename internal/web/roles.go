package web

import (
	"context"
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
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

// A list of containers carries its account's limits in its type.
type (
	deployerRows []engine.ContainerInfo
	viewerRows   []engine.ContainerInfo
)

func (deployerRows) CanRun() bool { return true }
func (deployerRows) CanOwn() bool { return false }
func (viewerRows) CanRun() bool   { return false }
func (viewerRows) CanOwn() bool   { return false }

func containerRowsFor(rows []engine.ContainerInfo, m may) any {
	switch {
	case !m.CanRun():
		return viewerRows(rows)
	case !m.CanOwn():
		return deployerRows(rows)
	}
	return rows
}

// canRun and canOwn are CanRun and CanOwn for a template's data that may carry
// no limits.
func canRun(data any) bool {
	m, ok := data.(interface{ CanRun() bool })
	return !ok || m.CanRun()
}

func canOwn(data any) bool {
	m, ok := data.(interface{ CanOwn() bool })
	return !ok || m.CanOwn()
}
