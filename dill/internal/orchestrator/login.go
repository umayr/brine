package orchestrator

import "context"

type loginKey struct{}

type login struct{ registry, username, password string }

// WithLogin returns a context whose image pulls sign in to registry, which must
// be the one of the image pulled: the engine sends the login where the image's
// name leads it.
func WithLogin(ctx context.Context, registry, username, password string) context.Context {
	return context.WithValue(ctx, loginKey{}, login{registry, username, password})
}

func loginFrom(ctx context.Context) (login, bool) {
	l, ok := ctx.Value(loginKey{}).(login)
	return l, ok
}
