package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/distribution/reference"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/registry"

	"github.com/umayr/brine/dill/host"
)

// RegistryPullCredentials are scoped to an explicitly named registry authority.
type RegistryPullCredentials struct {
	Registry string
	Username string
	Password string
	// Saved says it is a login saved in Brine. Its registry is what
	// host.LoginReference gives for the image, so any address, and docker.io for
	// Docker Hub, which a typed one may not name.
	Saved bool
	// Checked says the host asked the registry with a saved one already.
	Checked bool
}

// RegistryCredentialPuller is an optional engine capability, not part of Engine.
type RegistryCredentialPuller interface {
	PullImageWithRegistryCredentials(context.Context, string, RegistryPullCredentials) (io.ReadCloser, error)
}

var errRegistryPull = errors.New("authenticated registry pull unavailable or invalid")

// ErrPullRefused means the engine answered the request to pull and said no: a
// refused login, a forbidden or malformed request. Nothing was pulled. It is not
// a transport failure, which leaves the outcome unknown. It carries no text from
// the engine or the registry.
var ErrPullRefused = errors.New("the engine refused the pull")

// ErrPullLogin is ErrPullRefused for a missing or wrong login.
var ErrPullLogin error = loginRefusal{}

type loginRefusal struct{}

func (loginRefusal) Error() string        { return "the engine refused the pull: a registry login is needed" }
func (loginRefusal) Is(target error) bool { return target == ErrPullRefused }

// PullRefused reports whether err is the engine's own refusal of a pull, as
// ErrPullRefused or as the API error the engine's client reports for an HTTP
// answer. A missing image is not included: it has its own answer. Errors with no
// answer (a connection that failed, a deadline, an engine error) are not.
func PullRefused(err error) bool {
	return errors.Is(err, ErrPullRefused) || cerrdefs.IsUnauthorized(err) || cerrdefs.IsPermissionDenied(err) ||
		cerrdefs.IsInvalidArgument(err) || cerrdefs.IsFailedPrecondition(err) || cerrdefs.IsNotImplemented(err)
}

// validRegistryPull requires an explicit, exact authority, rather than Docker's
// implicit registry normalization. It intentionally accepts only DNS hostnames.
func validRegistryPull(ref string, c RegistryPullCredentials) bool {
	if c.Username == "" || len(c.Username) > 256 || c.Password == "" || len(c.Password) > 4096 || c.Registry == "" || strings.ContainsAny(ref, " \t\r\n") {
		return false
	}
	if c.Saved {
		return host.LoginRegistry(host.Docker, ref) == c.Registry
	}
	authority := c.Registry
	if strings.ToLower(authority) != authority || strings.ContainsAny(authority, "/@[] \t\r\n") || strings.Count(authority, ":") > 1 {
		return false
	}
	name, port, hasPort := strings.Cut(authority, ":")
	if hasPort {
		if port == "" {
			return false
		}
		for _, r := range port {
			if r < '0' || r > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}
	if name == "" || len(name) > 253 || net.ParseIP(name) != nil || name == "docker.io" || name == "index.docker.io" || name == "registry-1.docker.io" || (name == "localhost" && !hasPort) || (name != "localhost" && !strings.Contains(name, ".")) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '-' {
				return false
			}
		}
	}
	first, _, ok := strings.Cut(ref, "/")
	if !ok || first != authority {
		return false
	}
	named, err := reference.ParseNormalizedNamed(ref)
	return err == nil && reference.Domain(named) == authority
}

// PlatformPuller pulls the platform a service names, such as "linux/arm64",
// with credentials when creds is not nil. It is optional, as
// RegistryCredentialPuller is.
type PlatformPuller interface {
	PullImagePlatform(ctx context.Context, ref, platform string, creds *RegistryPullCredentials) (io.ReadCloser, error)
}

var platformPattern = regexp.MustCompile(`^[a-z0-9_]+(/[a-z0-9_.]+){0,2}$`)

// ValidPlatform reports whether platform can be asked of a pull.
func ValidPlatform(platform string) bool {
	return len(platform) <= 64 && platformPattern.MatchString(platform)
}

// PullImagePlatform pulls ref for one platform. Errors with credentials are
// fixed, as for PullImageWithRegistryCredentials.
func (d *DockerEngine) PullImagePlatform(ctx context.Context, ref, platform string, creds *RegistryPullCredentials) (io.ReadCloser, error) {
	if !ValidPlatform(platform) || d == nil || d.cli == nil {
		return nil, fmt.Errorf("%w: not a platform", cerrdefs.ErrInvalidArgument)
	}
	options := image.PullOptions{Platform: platform}
	if creds != nil {
		if !validRegistryPull(ref, *creds) {
			return nil, errRegistryPull
		}
		payload, err := registry.EncodeAuthConfig(registry.AuthConfig{Username: creds.Username, Password: creds.Password, ServerAddress: creds.Registry})
		if err != nil {
			return nil, errRegistryPull
		}
		options.RegistryAuth = payload
	}
	Changed()
	stream, err := d.cli.ImagePull(ctx, ref, options)
	if err != nil && creds != nil {
		if PullNeedsLogin(err) {
			return nil, ErrPullLogin
		}
		if PullRefused(err) {
			return nil, ErrPullRefused
		}
		return nil, errRegistryPull
	}
	if err != nil {
		return nil, err
	}
	return changedOnClose{stream}, nil
}

// PullImagePlatform forwards the optional capability; it never falls back to a
// pull of the engine's own platform.
func (g *LifecycleGuard) PullImagePlatform(ctx context.Context, ref, platform string, creds *RegistryPullCredentials) (io.ReadCloser, error) {
	puller, ok := g.Engine.(PlatformPuller)
	if !ok {
		return nil, fmt.Errorf("%w: this engine cannot pull for a platform", cerrdefs.ErrNotImplemented)
	}
	stream, err := puller.PullImagePlatform(ctx, ref, platform, creds)
	if err != nil && creds != nil {
		if errors.Is(err, ErrPullLogin) {
			return nil, ErrPullLogin
		}
		if errors.Is(err, ErrPullRefused) {
			return nil, ErrPullRefused
		}
		return nil, errRegistryPull
	}
	return stream, err
}

// PullImageWithRegistryCredentials sends credentials only to the configured
// trusted Docker daemon. Its registry token challenges, mirrors, and TLS trust
// configuration must also be trusted. The caller must close the returned stream.
// Errors deliberately exclude input, credentials, and SDK error details.
func (d *DockerEngine) PullImageWithRegistryCredentials(ctx context.Context, ref string, creds RegistryPullCredentials) (io.ReadCloser, error) {
	if !validRegistryPull(ref, creds) || d == nil || d.cli == nil {
		return nil, errRegistryPull
	}
	payload, err := registry.EncodeAuthConfig(registry.AuthConfig{Username: creds.Username, Password: creds.Password, ServerAddress: creds.Registry})
	if err != nil {
		return nil, errRegistryPull
	}
	Changed()
	stream, err := d.cli.ImagePull(ctx, ref, image.PullOptions{RegistryAuth: payload})
	if err != nil {
		if PullNeedsLogin(err) {
			return nil, ErrPullLogin
		}
		if PullRefused(err) {
			return nil, ErrPullRefused
		}
		return nil, errRegistryPull
	}
	return changedOnClose{stream}, nil
}

// PullImageWithRegistryCredentials forwards only the optional capability; it
// never falls back to an unauthenticated pull. Wrapped errors are suppressed.
func (g *LifecycleGuard) PullImageWithRegistryCredentials(ctx context.Context, ref string, creds RegistryPullCredentials) (io.ReadCloser, error) {
	if !validRegistryPull(ref, creds) || g == nil {
		return nil, errRegistryPull
	}
	puller, ok := g.Engine.(RegistryCredentialPuller)
	if !ok {
		return nil, errRegistryPull
	}
	stream, err := puller.PullImageWithRegistryCredentials(ctx, ref, creds)
	if err != nil {
		if errors.Is(err, ErrPullLogin) {
			return nil, ErrPullLogin
		}
		if errors.Is(err, ErrPullRefused) {
			return nil, ErrPullRefused
		}
		return nil, errRegistryPull
	}
	return stream, nil
}

// ValidRegistryPull reports whether the credentials may be used to pull ref:
// their registry must be the one ref names.
func ValidRegistryPull(ref string, c RegistryPullCredentials) bool { return validRegistryPull(ref, c) }
