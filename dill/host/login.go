package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/distribution/reference"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Login signs an Apply's pulls in to one registry.
type Login struct {
	// Registry is what [LoginRegistry] gives for the images to use it for.
	Registry string
	Username string
	Password string `json:"-"`
}

// String leaves out the user name and the password.
func (l Login) String() string { return "login for " + l.Registry }

// GoString is String.
func (l Login) GoString() string { return l.String() }

// dockerHub are the names Docker Hub's registry goes by. The first stands for
// all of them.
var dockerHub = []string{"docker.io", "index.docker.io", "registry-1.docker.io"}

// LoginRegistry is the registry whose login a pull of image takes, with its
// port when the image names one, and docker.io for any name of Docker Hub.
//
// It is empty for what is not an image reference and, on Podman, for a name
// without a registry: the host's own settings then say which registries are
// asked, and a login must not reach another than its own.
func LoginRegistry(engine EngineKind, image string) string {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return ""
	}
	domain := reference.Domain(named)
	if slices.Contains(dockerHub, domain) {
		first, _, _ := strings.Cut(image, "/")
		if engine == Podman && !slices.Contains(dockerHub, first) {
			return ""
		}
		return dockerHub[0]
	}
	return domain
}

func checkLogins(logins []Login) error {
	for _, l := range logins {
		if l.Registry == "" || l.Username == "" || l.Password == "" {
			return &Error{Reason: ReasonInvalidRequest, Detail: "a login needs a registry, a user name and a password"}
		}
	}
	return nil
}

// signedPull pulls image with the request's login for its registry, if any.
func (a *applyRun) signedPull(ctx context.Context, image string, pull func(context.Context) error) error {
	registry := LoginRegistry(a.h.kind, image)
	i := slices.IndexFunc(a.req.Logins, func(l Login) bool { return l.Registry == registry })
	if i < 0 {
		err := pull(ctx)
		if err != nil && pullCause(err.Error()) == causeRefused {
			return fmt.Errorf("%s refused it, and no saved login was used: %w", registryName(image), err)
		}
		return err
	}
	l := a.req.Logins[i]
	err := pull(orchestrator.WithLogin(ctx, registry, l.Username, l.Password))
	if err == nil {
		return nil
	}
	return &signedPullError{text: fmt.Sprintf("pull %s with the saved login for %s: %s", image, registry, pullCause(err.Error())), err: err}
}

func registryName(image string) string {
	if named, err := reference.ParseNormalizedNamed(image); err == nil {
		return reference.Domain(named)
	}
	return "the registry"
}

// signedPullError stands for the engine's error of a pull with a login. That
// one is text of the registry's, which was sent the login and can repeat it, so
// only whether the pull was cancelled or ran out of time can be asked of it.
type signedPullError struct {
	text string
	err  error
}

func (e *signedPullError) Error() string { return e.text }
func (e *signedPullError) Is(target error) bool {
	return (target == context.Canceled || target == context.DeadlineExceeded) && errors.Is(e.err, target)
}

const (
	causeRefused = "the registry refused it"
	causeUnknown = "it failed, and what the engine said is left out because a login was used"
)

// pullCauses are the words engines use for the usual ways a pull fails, in
// lower case.
var pullCauses = []struct {
	cause string
	words []string
}{
	{causeRefused, []string{"unauthorized", "authentication required", "no basic auth credentials", "invalid username/password", "forbidden", "denied:", "resource is denied", "access denied"}},
	{"the registry's rate limit is reached", []string{"toomanyrequests", "too many requests", "rate limit"}},
	{"the registry does not have it", []string{"manifest unknown", "name unknown", "not found"}},
	{"the host does not trust the registry's certificate", []string{"x509", "certificate"}},
	{"the host's disk is full", []string{"no space left on device"}},
	{"the registry did not answer", []string{"no such host", "connection refused", "timeout", "deadline exceeded"}},
}

func pullCause(text string) string {
	text = strings.ToLower(text)
	for _, c := range pullCauses {
		if slices.ContainsFunc(c.words, func(word string) bool { return strings.Contains(text, word) }) {
			return c.cause
		}
	}
	return causeUnknown
}
