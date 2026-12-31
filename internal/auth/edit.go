package auth

import (
	"context"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/store"
)

// Edit is never the role owner. A person whose line gives it on a stack has the
// role deployer there, so that every check for an owner still refuses them, and
// reaches editRoutes besides.

// editRoutes are what Edit adds to Deploy, on a stack the line covers. A route
// that is not here stays as closed as it is to Deploy, and no token reaches
// any of them. The value is set for a route of the stack's files, which are
// only a workspace stack's to change: the checkout of a stack from Git can be
// shared with other stacks.
var editRoutes = map[string]bool{
	// The editor: a file saved, added, replaced and deleted, the main file, and
	// the check and format of what is typed.
	"GET /stacks/{host}/{name}/edit":                    true,
	"PUT /web/stacks/{host}/{name}":                     true,
	"PUT /web/stacks/{host}/{name}/files/{filename}":    true,
	"DELETE /web/stacks/{host}/{name}/files/{filename}": true,
	"POST /web/stacks/{host}/{name}/files":              true,
	"POST /web/stacks/{host}/{name}/files/upload":       true,
	"POST /web/stacks/{host}/{name}/entrypoint":         true,
	"POST /web/stacks/{host}/{name}/validate":           true,
	"POST /web/stacks/{host}/{name}/fmt":                true,
	// Bringing an earlier version back as the files.
	"GET /stacks/{host}/{name}/restore":  true,
	"POST /stacks/{host}/{name}/restore": true,

	// The stack's variables, and the values typed for its secrets. Not the
	// bindings to a provider, which give the stack what the provider holds.
	"GET /stacks/{host}/{name}/variables":              false,
	"POST /stacks/{host}/{name}/variables":             false,
	"GET /web/stacks/{host}/{name}/variables":          false,
	"GET /web/stacks/{host}/{name}/managed-secrets":    false,
	"GET /web/stacks/{host}/{name}/needed-secrets":     false,
	"POST /stacks/{host}/{name}/managed-secrets/typed": false,
}

// editable reports whether route is one an Edit line may open to info's kind of
// credential.
func editable(info requestInfo, route string) bool {
	_, listed := editRoutes[route]
	return listed && info.method == "cookie"
}

// SetStackFiles is startup-only: when the stack of an ID was made, and whether
// its files are of Git. Without it, or for a stack that cannot be read, Edit
// opens nothing.
func (a *Authenticator) SetStackFiles(read func(id store.StackID) (made time.Time, git bool, err error)) {
	a.stackFiles = read
}

// editableStack reports whether the stack is still this very one and, for a
// route of its files, whether they are Brine's own.
func (a *Authenticator) editableStack(stack *BoundStack, files bool) bool {
	if a.stackFiles == nil {
		return false
	}
	made, git, err := a.stackFiles(stack.ID)
	return err == nil && made.Equal(stack.Made) && !(files && git)
}

// admitEdit admits a request that the role refuses, where an Edit line on its
// stack opens route.
func (a *Authenticator) admitEdit(info *requestInfo, route string) bool {
	files, listed := editRoutes[route]
	if !listed || !info.edits || info.heldStack == nil || !a.editableStack(info.heldStack, files) {
		return false
	}
	info.byEdit, info.editFiles = true, files
	return true
}

// Edits reports whether ctx's request is of a person whose line gives Edit on
// the stack of its address, so that a page offers what editRoutes does. It says
// nothing of the owner's other rights.
func Edits(ctx context.Context) bool {
	info, _ := ctx.Value(ctxKey{}).(requestInfo)
	return info.edits
}

// StillEdits reports whether r may still change the stack. It is asked of a
// request that only an Edit line admitted, under the stack's lock and again
// right before a write: since then the line may have been lowered or removed,
// the person disabled, the address given to another stack or the stack's files
// to Git. Any other request is not asked about.
func (a *Authenticator) StillEdits(r *http.Request, id store.StackID) bool {
	info, _ := r.Context().Value(ctxKey{}).(requestInfo)
	if !info.byEdit {
		return true
	}
	if info.heldStack.ID != id || !a.editableStack(info.heldStack, info.editFiles) {
		return false
	}
	sess := a.sessionFromRequest(r)
	if sess == nil || sess.life.Err() != nil {
		return false
	}
	return a.resolve(a.linesOf(sess.person)).level(id, info.heldStack.Made) >= LevelEdit
}
