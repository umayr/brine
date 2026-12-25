package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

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

// LoginReference is the rule for which login a pull of image takes: registry is
// the one it is for, with its port when the image names one, and docker.io for
// any name of Docker Hub. full is the image's name with that registry, which is
// what the engine must be given with a login.
//
// Both are empty for what is not an image reference and, on Podman, for a name
// without a registry, "docker.io" by itself included: the host's own settings
// then say which registries are asked, and a login must not reach another than
// its own.
func LoginReference(engine EngineKind, image string) (registry, full string) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return "", ""
	}
	registry = reference.Domain(named)
	if slices.Contains(dockerHub, registry) {
		first, _, path := strings.Cut(image, "/")
		if engine == Podman && (!path || !slices.Contains(dockerHub, first)) {
			return "", ""
		}
		registry = dockerHub[0]
	}
	return registry, named.String()
}

// LoginRegistry is the registry of [LoginReference].
func LoginRegistry(engine EngineKind, image string) string {
	registry, _ := LoginReference(engine, image)
	return registry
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
func (a *applyRun) signedPull(ctx context.Context, image string, pull func(image string, login *orchestrator.Login) error) error {
	registry, full := LoginReference(a.h.kind, image)
	i := slices.IndexFunc(a.req.Logins, func(l Login) bool { return l.Registry == registry })
	if i < 0 {
		err := pull(image, nil)
		if err != nil && pullCause(err.Error()) == ErrLoginRefused.Error() {
			return fmt.Errorf("%s refused it, and no saved login was used: %w", cmp.Or(registry, "the registry"), err)
		}
		return err
	}
	l := a.req.Logins[i]
	// Once for each registry of the request, whatever image comes first.
	check, _ := a.loginChecks.LoadOrStore(registry, sync.OnceValue(func() error { return CheckLogin(ctx, full, l) }))
	err := check.(func() error)()
	cause := ErrLoginRefused.Error()
	switch err {
	case nil:
		if err = pull(full, &orchestrator.Login{Registry: registry, Username: l.Username, Password: l.Password}); err == nil {
			return nil
		}
		cause = pullCause(err.Error())
	case ErrLoginRefused:
	default:
		return &signedPullError{text: fmt.Sprintf("pull %s: The login for %s was not sent: %s", image, registry, err), err: ctx.Err()}
	}
	return &signedPullError{text: fmt.Sprintf("pull %s with the saved login for %s: %s", image, registry, cause), err: errors.Join(err, ctx.Err())}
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

const causeUnknown = "it failed, and what the engine said is left out because a login was used"

// LoginAnswers are the words, in lower case, that engines and registries use
// only for a missing or refused login. An engine often reports one as its own
// internal error, so the status alone does not say it.
var LoginAnswers = []string{
	"no basic auth credentials",
	"401 unauthorized",
	"unauthorized: authentication required",
	"unauthorized: incorrect username or password",
	"invalid username/password",
}

// pullCauses are the words engines use for the usual ways a pull fails, in
// lower case.
var pullCauses = []struct {
	cause string
	words []string
}{
	// Any refusal, also one that a login might not change.
	{ErrLoginRefused.Error(), append([]string{"unauthorized", "authentication required", "forbidden", "denied:", "resource is denied", "access denied"}, LoginAnswers...)},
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
