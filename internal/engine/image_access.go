package engine

import (
	"context"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
)

// ImageAccess is what a registry answers when an image is asked for without a
// login.
type ImageAccess int

const (
	ImageAccessUnknown ImageAccess = iota
	ImageAccessOpen
	ImageAccessLoginRequired
)

// ImageAccessChecker is an optional engine capability, not part of Engine. It
// downloads nothing.
type ImageAccessChecker interface {
	CheckImageAccess(context.Context, string) ImageAccess
}

// loginAnswers are the words engines and registries use for a missing or
// refused login. An engine often reports them as its own internal error, so the
// status alone does not say it.
var loginAnswers = []string{
	"no basic auth credentials",
	"401 unauthorized",
	"unauthorized: authentication required",
	"unauthorized: incorrect username or password",
	"invalid username/password",
}

// LoginAnswer reports whether an engine's error text is a definite
// authentication refusal. Anything unclear is not.
func LoginAnswer(text string) bool {
	text = strings.ToLower(text)
	for _, answer := range loginAnswers {
		if strings.Contains(text, answer) {
			return true
		}
	}
	return false
}

// PullNeedsLogin is LoginAnswer for the error of an engine call.
func PullNeedsLogin(err error) bool {
	return err != nil && (cerrdefs.IsUnauthorized(err) || LoginAnswer(err.Error()))
}

func (e *DockerEngine) CheckImageAccess(ctx context.Context, ref string) ImageAccess {
	if e == nil || e.cli == nil {
		return ImageAccessUnknown
	}
	_, err := e.cli.DistributionInspect(ctx, ref, "")
	switch {
	case err == nil:
		return ImageAccessOpen
	case PullNeedsLogin(err) || cerrdefs.IsPermissionDenied(err):
		return ImageAccessLoginRequired
	}
	return ImageAccessUnknown
}

// CheckImageAccess forwards only the optional capability.
func (g *LifecycleGuard) CheckImageAccess(ctx context.Context, ref string) ImageAccess {
	if g == nil {
		return ImageAccessUnknown
	}
	if c, ok := g.Engine.(ImageAccessChecker); ok {
		return c.CheckImageAccess(ctx, ref)
	}
	return ImageAccessUnknown
}
