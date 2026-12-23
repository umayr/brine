package orchestrator

// Podman finds what it is asked to remove by more than its name: a volume by
// the start of its name, an image by a short name in any registry, a container
// by the start of its ID. Its Go binding also sends a request again when the
// connection fails, so a second send could remove something else. Everything
// here makes a removal act on the one thing that was meant.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/containers/podman/v5/pkg/bindings"
	"github.com/containers/podman/v5/pkg/bindings/images"
)

// sendOnce gives the bindings a connection that sends its request at most once.
type sendOnce struct{ context.Context }

func (c sendOnce) Value(key any) any {
	value := c.Context.Value(key)
	conn, ok := value.(*bindings.Connection)
	if !ok {
		return value
	}
	only, client := *conn, *conn.Client
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = &onceTransport{next: next}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	only.Client = &client
	return &only
}

type onceTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent bool
	err  error
}

func (t *onceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sent {
		if t.err != nil {
			return nil, t.err
		}
		return nil, errors.New("the request is not sent again")
	}
	t.sent = true
	response, err := t.next.RoundTrip(r)
	t.err = err
	return response, err
}

func (p *PodmanEngine) removalContext(ctx context.Context) context.Context {
	return sendOnce{p.operationContext(ctx)}
}

// longerNames are the volumes whose names start with name, which Podman removes
// in its place once it is gone.
func longerNames(all []string, name string) []string {
	var out []string
	for _, other := range all {
		if other != name && strings.HasPrefix(other, name) {
			out = append(out, other)
		}
	}
	slices.Sort(out)
	return out
}

// couldTake reports whether Podman may remove other when asked for name, once
// name is gone. It looks for names that start with name, in SQL: letter case is
// ignored, and older versions let an underscore stand for any character.
func couldTake(name, other string) bool {
	if len(other) < len(name) {
		return false
	}
	for i := range len(name) {
		if name[i] != '_' && !strings.EqualFold(name[i:i+1], other[i:i+1]) {
			return false
		}
	}
	return true
}

func longerReason(longer []string) string {
	return "another volume's name starts with this one (" + strings.Join(longer, ", ") + "), and Podman could delete that instead"
}

// volumeRemoval is what removing one volume asks of an engine.
type volumeRemoval struct {
	podman          bool
	list            func(context.Context) ([]string, error)
	remove          func(context.Context) error
	notFound, inUse func(error) bool
}

// run removes the volume of exactly this name, unforced. kept says why it was
// left, which only an engine that refused or was never asked says. An error
// means that what happened to the data is not known. On Podman the volumes are
// listed before and after, so that taking another one for it is never missed.
// Any other volume that went meanwhile was someone else's to remove.
func (v volumeRemoval) run(ctx context.Context, name string) (kept string, err error) {
	var before []string
	if v.podman {
		if before, err = v.list(ctx); err != nil {
			return "the volumes could not be listed: " + err.Error(), nil
		}
		if !slices.Contains(before, name) {
			return "", nil
		}
		if longer := longerNames(before, name); len(longer) > 0 {
			return longerReason(longer), nil
		}
	}
	err = v.remove(ctx)
	if v.podman {
		after, listErr := v.list(ctx)
		if listErr != nil {
			return "", fmt.Errorf("what was removed is not known: the volumes could not be listed afterwards: %w", errors.Join(listErr, err))
		}
		var gone []string
		for _, other := range before {
			if other != name && couldTake(name, other) && !slices.Contains(after, other) {
				gone = append(gone, other)
			}
		}
		if len(gone) > 0 {
			return "", errors.Join(fmt.Errorf("other volumes are gone too: %s", strings.Join(gone, ", ")), err)
		}
	}
	switch {
	case err == nil || v.notFound(err):
		return "", nil
	case v.inUse(err):
		return "the engine refused: " + err.Error(), nil
	}
	return "", fmt.Errorf("%w; the volume's data may be partly gone", err)
}

// removeMarker removes one of Dill's marker volumes.
func removeMarker(kept string, err error) error {
	if err == nil && kept != "" {
		return errors.New(kept)
	}
	return err
}

// removalTarget is what to ask Podman to remove for a reference: the image's
// full ID, or the one full name of it that the reference means.
func (p *PodmanEngine) removalTarget(ctx context.Context, ref string) (string, error) {
	data, err := images.GetImage(p.operationContext(ctx), ref, nil)
	if err != nil {
		return "", err
	}
	if data == nil || data.ImageData == nil || data.ID == "" {
		return "", errors.New("inspect returned an empty ID")
	}
	if id := strings.TrimPrefix(ref, "sha256:"); strings.HasPrefix(data.ID, id) {
		return data.ID, nil
	}
	name, digest, digested := strings.Cut(ref, "@")
	if tagged := strings.LastIndex(name, ":") > strings.LastIndex(name, "/"); digested && tagged {
		name = name[:strings.LastIndex(name, ":")]
	} else if !digested && !tagged {
		name += ":latest"
	}
	names := data.RepoTags
	if digested {
		name, names = name+"@"+digest, data.RepoDigests
	}
	for _, full := range []string{name, "localhost/" + name, "docker.io/library/" + name, "docker.io/" + name} {
		if slices.Contains(names, full) {
			return full, nil
		}
	}
	var matches []string
	for _, full := range names {
		if strings.HasSuffix(full, "/"+name) {
			matches = append(matches, full)
		}
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("%w: it cannot be told which of its names is meant", ErrImageKept)
	}
	return matches[0], nil
}
