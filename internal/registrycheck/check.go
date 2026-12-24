// Package registrycheck says whether a registry has another image under a tag
// than the one that runs. It downloads no image.
//
// It asks the registry with HEAD, which Docker Hub does not count as a pull.
// Docker's distribution inspect reads the manifest with GET, which counts on
// every call, and Podman's API has no such call, so neither engine is asked.
package registrycheck

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Local is what the engine says of an image that runs.
type Local struct {
	// RepoDigests are the engine's "repository@digest" names of the image.
	RepoDigests               []string
	OS, Architecture, Variant string
	// Source is the image's org.opencontainers.image.source label.
	Source string
}

// Why the answer cannot be told.
var (
	ErrPinned     = errors.New("pinned to a digest")
	ErrLocal      = errors.New("not pulled from this repository")
	ErrLogin      = errors.New("the registry needs a login")
	ErrNotFound   = errors.New("the registry does not have it")
	ErrRateLimit  = errors.New("the registry's rate limit is reached")
	ErrNoAnswer   = errors.New("the registry did not answer")
	ErrNoPlatform = errors.New("the registry has none for this platform")
	ErrTooMany    = errors.New("the repository has too many tags")
)

// A listing is bounded, since some repositories have tens of thousands of
// tags: tagPages requests of up to tagPageSize tags each.
const (
	tagPages    = 50
	tagPageSize = 1000
)

// Tags are all the tags of the reference's repository, or ErrTooMany: a part of
// the list, which is in no useful order, says nothing about what is newest.
func Tags(ctx context.Context, ref string) ([]string, error) {
	_, tag, err := parse(ref)
	if err != nil {
		return nil, err
	}
	puller, err := remote.NewPuller(append(options(ctx), remote.WithPageSize(tagPageSize))...)
	if err != nil {
		return nil, ErrNoAnswer
	}
	lister, err := puller.Lister(ctx, tag.Context())
	if err != nil {
		return nil, classify(err)
	}
	var out []string
	for pages := 0; lister.HasNext(); pages++ {
		if pages == tagPages {
			return nil, ErrTooMany
		}
		page, err := lister.Next(ctx)
		if err != nil {
			return nil, classify(err)
		}
		out = append(out, page.Tags...)
	}
	return out, nil
}

// Pin takes apart a reference that names a digest. tagged is the reference
// without it, empty when there is no tag to ask for, and held the
// "repository@digest" that is written. ok is false for a reference with no
// digest.
func Pin(ref string) (tagged, held string, ok bool) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", "", false
	}
	digested, ok := named.(reference.Digested)
	if !ok {
		return "", "", false
	}
	if t, has := named.(reference.Tagged); has {
		tagged = named.Name() + ":" + t.Tag()
	}
	return tagged, named.Name() + "@" + digested.Digest().String(), true
}

// Head is the digest the registry has under the reference's tag now.
func Head(ctx context.Context, ref string) (string, error) {
	_, tag, err := parse(ref)
	if err != nil {
		return "", err
	}
	d, err := remote.Head(tag, options(ctx)...)
	if err != nil {
		return "", classify(err)
	}
	return d.Digest.String(), nil
}

// Held are the digests under which local was pulled from the reference's
// repository. It is empty for an image built or loaded on the host.
func Held(ref string, local Local) []string {
	named, _, err := parse(ref)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range local.RepoDigests {
		r, err := reference.ParseNormalizedNamed(entry)
		if digested, ok := r.(reference.Digested); err == nil && ok && r.Name() == named.Name() {
			out = append(out, digested.Digest().String())
		}
	}
	slices.Sort(out)
	return out
}

// Current says whether local is what the registry has under the tag, whose
// digest Head reported. A digest the engine holds answers without asking. A
// multi-platform index that is new is read, to compare the manifest of the
// image's own platform: an index also changes when only another platform was
// rebuilt. Those reads count as pulls on Docker Hub.
func Current(ctx context.Context, ref, digest string, local Local) (bool, error) {
	held := Held(ref, local)
	if len(held) == 0 {
		return false, ErrLocal
	}
	if slices.Contains(held, digest) {
		return true, nil
	}
	_, tag, err := parse(ref)
	if err != nil {
		return false, err
	}
	now, index, err := platformDigest(ctx, tag.Context().Digest(digest), local)
	if err != nil || !index {
		return false, err
	}
	if slices.Contains(held, now) {
		return true, nil
	}
	for _, h := range held[:min(len(held), 2)] {
		// An old index the registry no longer has says nothing; the tag moved.
		if was, index, err := platformDigest(ctx, tag.Context().Digest(h), local); err == nil && index && was == now {
			return true, nil
		}
	}
	return false, nil
}

// platformDigest reads the manifest at ref. For an index it is the digest of
// local's platform in it.
func platformDigest(ctx context.Context, ref name.Digest, local Local) (string, bool, error) {
	d, err := remote.Get(ref, options(ctx)...)
	if err != nil {
		return "", false, classify(err)
	}
	if !d.MediaType.IsIndex() {
		return d.Digest.String(), false, nil
	}
	index, err := d.ImageIndex()
	if err != nil {
		return "", true, ErrNoAnswer
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return "", true, ErrNoAnswer
	}
	best := ""
	for _, m := range manifest.Manifests {
		p := m.Platform
		if p == nil || p.OS != local.OS || p.Architecture != local.Architecture {
			continue
		}
		if variant(*p) == variant(v1.Platform{Architecture: local.Architecture, Variant: local.Variant}) {
			return m.Digest.String(), true, nil
		}
		if local.Variant == "" && best == "" {
			best = m.Digest.String()
		}
	}
	if best == "" {
		return "", true, ErrNoPlatform
	}
	return best, true, nil
}

func variant(p v1.Platform) string {
	if p.Architecture == "arm64" && p.Variant == "" {
		return "v8"
	}
	return p.Variant
}

func parse(ref string) (reference.Named, name.Reference, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	if _, pinned := named.(reference.Digested); pinned {
		return nil, nil, ErrPinned
	}
	named = reference.TagNameOnly(named)
	// The familiar form, so that Docker Hub is reached at its registry's name.
	tag, err := name.ParseReference(reference.FamiliarString(named))
	if err != nil {
		return nil, nil, ErrNotFound
	}
	return named, tag, nil
}

// options sign in with the logins found where the caller runs: Docker's
// config.json or containers' auth.json.
func options(ctx context.Context) []remote.Option {
	return []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain),
		remote.WithRetryBackoff(remote.Backoff{Steps: 1}), remote.WithRetryStatusCodes()}
}

// classify drops the registry's own text, which may hold anything.
func classify(err error) error {
	var answer *transport.Error
	if errors.As(err, &answer) {
		switch answer.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return ErrLogin
		case http.StatusNotFound:
			return ErrNotFound
		case http.StatusTooManyRequests:
			return ErrRateLimit
		}
	}
	return ErrNoAnswer
}
