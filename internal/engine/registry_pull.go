package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/registry"
)

// RegistryPullCredentials are scoped to an explicitly named registry authority.
type RegistryPullCredentials struct {
	Registry string
	Username string
	Password string
}

// RegistryCredentialPuller is an optional engine capability, not part of Engine.
type RegistryCredentialPuller interface {
	PullImageWithRegistryCredentials(context.Context, string, RegistryPullCredentials) (io.ReadCloser, error)
}

var errRegistryPull = errors.New("authenticated registry pull unavailable or invalid")

// validRegistryPull requires an explicit, exact authority, rather than Docker's
// implicit registry normalization. It intentionally accepts only DNS hostnames.
func validRegistryPull(ref string, c RegistryPullCredentials) bool {
	if c.Username == "" || len(c.Username) > 256 || c.Password == "" || len(c.Password) > 4096 || c.Registry == "" || strings.ContainsAny(ref, " \t\r\n") {
		return false
	}
	authority := c.Registry
	if strings.ToLower(authority) != authority || strings.ContainsAny(authority, "/@[] \t\r\n") || strings.Count(authority, ":") > 1 {
		return false
	}
	host, port, hasPort := strings.Cut(authority, ":")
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
	if host == "" || len(host) > 253 || net.ParseIP(host) != nil || host == "docker.io" || host == "index.docker.io" || host == "registry-1.docker.io" || (host == "localhost" && !hasPort) || (host != "localhost" && !strings.Contains(host, ".")) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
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
	stream, err := d.cli.ImagePull(ctx, ref, image.PullOptions{RegistryAuth: payload})
	if err != nil {
		return nil, errRegistryPull
	}
	return stream, nil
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
		return nil, errRegistryPull
	}
	return stream, nil
}

// ValidRegistryPull reports whether the credentials may be used to pull ref:
// their registry must be the one ref names.
func ValidRegistryPull(ref string, c RegistryPullCredentials) bool { return validRegistryPull(ref, c) }
