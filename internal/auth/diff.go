package auth

import (
	"context"
	"net/http"
)

// diffRoute plans files that are sent with it and saves none. Evaluating them
// reads the stack's variables, and its plan can show what they read, so it takes
// what a push takes: see judgePush. No session reaches it, and nobody without a
// token, also where sign-in is off.
const diffRoute = "POST /api/stacks/{host}/{name}/diff"

// NotComparer is what whoever may not compare files with a stack is told.
const NotComparer = "Comparing files takes the API token, or a token of the role owner."

type comparerKey struct{}

// MayDiff reports whether ctx's request was let in to compare files. Its
// handler asks, so that it gives nothing where the middleware did not judge.
func MayDiff(ctx context.Context) bool {
	may, _ := ctx.Value(comparerKey{}).(bool)
	return may
}

func (a *Authenticator) asksDiff(r *http.Request) bool {
	// Only a POST can be it, and naming a request's route is not free.
	if a == nil || r.Method != http.MethodPost {
		return false
	}
	route, ok := a.route(r)
	return ok && route == diffRoute
}

// serveDiff is Middleware for diffRoute.
func (a *Authenticator) serveDiff(w http.ResponseWriter, r *http.Request, next http.Handler) {
	refuse := func(info requestInfo, status int, why string) {
		noteIdentity(r.Context(), info.method, info.user)
		noteRole(r.Context(), info.role)
		noteRefusal(r.Context())
		writeJSONError(w, status, why)
	}
	secret := bearerToken(r)
	if secret == "" {
		if sess := a.sessionFromRequest(r); sess != nil {
			refuse(requestInfo{method: "cookie", user: sess.user, role: sess.role}, http.StatusForbidden, NotComparer)
			return
		}
		noteRefusal(r.Context())
		writeJSONError(w, http.StatusUnauthorized, NotComparer)
		return
	}
	info, expires, revoked, ok := a.whoseToken(secret)
	if !ok {
		noteRefusal(r.Context())
		writeJSONError(w, http.StatusUnauthorized, "invalid API token")
		return
	}
	switch status, _ := a.judgePush(r, info); status {
	case 0:
		serveBearer(w, r.WithContext(context.WithValue(r.Context(), comparerKey{}, true)), next, info, expires, revoked)
	case http.StatusNotFound:
		refuse(info, status, NoSuchStack)
	default:
		refuse(info, status, NotComparer)
	}
}
