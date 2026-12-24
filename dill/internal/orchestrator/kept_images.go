package orchestrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	imagetypes "github.com/docker/docker/api/types/image"

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/containers/podman/v5/pkg/bindings/images"
)

// TaggedImage is one name of a local image.
type TaggedImage struct {
	Ref string // repository:tag
	ID  string
}

// RunState is what a container is doing now.
type RunState struct {
	Running    bool
	Restarting bool
	Health     string // empty without a health check
	ExitCode   int
}

// ImageKeeper is what keeping replaced images needs. A tag is removed with
// RemoveImage, never forced.
type ImageKeeper interface {
	TagImage(ctx context.Context, id, repository, tag string) error
	TaggedImages(context.Context) ([]TaggedImage, error)
	RunState(ctx context.Context, id string) (RunState, error)
	RemoveImage(ctx context.Context, image string, force bool) error
}

func (d *DockerEngine) TagImage(ctx context.Context, id, repository, tag string) error {
	return d.cli.ImageTag(ctx, id, repository+":"+tag)
}

func (d *DockerEngine) TaggedImages(ctx context.Context) ([]TaggedImage, error) {
	list, err := d.cli.ImageList(ctx, imagetypes.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []TaggedImage
	for _, image := range list {
		for _, ref := range image.RepoTags {
			out = append(out, TaggedImage{Ref: ref, ID: image.ID})
		}
	}
	return out, nil
}

func (d *DockerEngine) RunState(ctx context.Context, id string) (RunState, error) {
	info, err := d.cli.ContainerInspect(ctx, id)
	if err != nil {
		return RunState{}, err
	}
	if info.State == nil {
		return RunState{}, errors.New("the engine reported no container state")
	}
	state := RunState{Running: info.State.Running, Restarting: info.State.Restarting, ExitCode: info.State.ExitCode}
	if info.State.Health != nil {
		state.Health = info.State.Health.Status
	}
	return state, nil
}

func (p *PodmanEngine) TagImage(ctx context.Context, id, repository, tag string) error {
	return images.Tag(p.operationContext(ctx), id, tag, repository, nil)
}

func (p *PodmanEngine) TaggedImages(ctx context.Context) ([]TaggedImage, error) {
	list, err := images.List(p.operationContext(ctx), nil)
	if err != nil {
		return nil, err
	}
	var out []TaggedImage
	for _, image := range list {
		for _, ref := range image.RepoTags {
			out = append(out, TaggedImage{Ref: ref, ID: image.ID})
		}
	}
	return out, nil
}

func (p *PodmanEngine) RunState(ctx context.Context, id string) (RunState, error) {
	data, err := containers.Inspect(p.operationContext(ctx), id, nil)
	if err != nil {
		return RunState{}, err
	}
	if data == nil || data.State == nil {
		return RunState{}, errors.New("the engine reported no container state")
	}
	state := RunState{Running: data.State.Running, Restarting: data.State.Restarting, ExitCode: int(data.State.ExitCode)}
	if data.State.Health != nil {
		state.Health = data.State.Health.Status
	}
	return state, nil
}

// A replaced image is kept by a tag Dill owns. The names of a stack and a
// service need not make a repository name, so their digests stand for them.
const keptRoot = "localhost/dill-kept/"

func keptPart(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

// DillImage reports whether ref is a name Dill gave an image, and which kind:
// "kept", "snapshot" or another.
func DillImage(ref string) (kind string, ours bool) {
	rest, ours := strings.CutPrefix(ref, "localhost/dill-")
	kind, _, _ = strings.Cut(rest, "/")
	return kind, ours
}

// KeptRepository holds the images kept for one service of a stack.
func KeptRepository(stack, service string) string {
	return keptRoot + keptPart(stack) + "/" + keptPart(service)
}

// KeptTag names an image replaced at a time. The time orders what is kept
// without a record beside the engine.
func KeptTag(at time.Time, id string) string {
	return strconv.FormatInt(at.UnixMilli(), 10) + "-" + strings.TrimPrefix(id, "sha256:")
}

// KeptImage is one of Dill's tags.
type KeptImage struct {
	Ref        string
	Repository string
	At         int64
	ID         string // without the algorithm
}

// KeptImages lists what is kept for a stack, newest first. A tag that does not
// read as one of Dill's is not Dill's to touch.
func KeptImages(ctx context.Context, keeper ImageKeeper, stack string) ([]KeptImage, error) {
	all, err := keeper.TaggedImages(ctx)
	if err != nil {
		return nil, err
	}
	prefix := keptRoot + keptPart(stack) + "/"
	var out []KeptImage
	for _, image := range all {
		repository, tag, ok := strings.Cut(strings.TrimPrefix(image.Ref, prefix), ":")
		if !ok || !strings.HasPrefix(image.Ref, prefix) {
			continue
		}
		at, id, ok := strings.Cut(tag, "-")
		n, err := strconv.ParseInt(at, 10, 64)
		if !ok || err != nil || len(id) != 64 {
			continue
		}
		out = append(out, KeptImage{Ref: image.Ref, Repository: prefix + repository, At: n, ID: strings.TrimPrefix(image.ID, "sha256:")})
	}
	slices.SortFunc(out, func(a, b KeptImage) int {
		return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(a.Ref, b.Ref))
	})
	return out, nil
}

// TrimKept is the tags of one repository, newest first, that go: beyond limit
// images, and older tags of an image already named. The image that runs now is
// left alone and not counted; the one just replaced is always among those
// kept.
func TrimKept(kept []KeptImage, running, replaced string, limit int) []string {
	running, replaced = strings.TrimPrefix(running, "sha256:"), strings.TrimPrefix(replaced, "sha256:")
	count := 0
	if replaced != running && slices.ContainsFunc(kept, func(k KeptImage) bool { return k.ID == replaced }) {
		count = 1
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range kept {
		switch {
		case seen[k.ID]:
			out = append(out, k.Ref)
		case k.ID == running || k.ID == replaced:
		case count < limit:
			count++
		default:
			out = append(out, k.Ref)
		}
		seen[k.ID] = true
	}
	return out
}
