package selfupgrade

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"

	"github.com/umayr/brine/internal/agentapi"
)

// tidyWait is how long removing earlier images may take.
const tidyWait = 5 * time.Minute

// tidy removes the releases earlier than before, the image of the agent that
// the upgrade j replaced. What fails is only logged, and left for the next
// upgrade.
func tidy(ctx context.Context, e Engine, j *journal, before string, logf func(format string, args ...any)) {
	ctx, cancel := context.WithTimeout(ctx, tidyWait)
	defer cancel()
	repo, ok := repository(j.Image)
	beforeRepo, version, tagged := releaseRef(before)
	if !ok || !tagged || beforeRepo != repo {
		return
	}
	earlier, err := unused(ctx, e, repo, version)
	if err != nil {
		logf("upgrading: earlier images are kept: %v", err)
		return
	}
	if len(earlier) == 0 {
		return
	}
	size := layers(ctx, e)
	removed := 0
	var failure error
	for _, ref := range earlier {
		// Never forced: the engine keeps what it still needs.
		if _, err := e.ImageRemove(ctx, ref, image.RemoveOptions{}); err != nil {
			failure = fmt.Errorf("%s: %w", ref, err)
			continue
		}
		removed++
	}
	if failure != nil {
		logf("upgrading: %d earlier images could not be removed, the last %v", len(earlier)-removed, failure)
	}
	if removed == 0 {
		return
	}
	freed := ""
	if now := layers(ctx, e); now >= 0 && size > now {
		freed = fmt.Sprintf(", which freed %d MB", (size-now)/1e6)
	}
	logf("upgrading: removed %d earlier images%s", removed, freed)
}

// releaseRef is the repository and the tag of ref, if the tag is all that picks
// its image.
func releaseRef(ref string) (repo, version string, ok bool) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", "", false
	}
	tagged, ok := named.(reference.NamedTagged)
	if _, pinned := named.(reference.Digested); !ok || pinned {
		return "", "", false
	}
	return reference.FamiliarName(named), tagged.Tag(), true
}

// unused are the references of repo to releases earlier than version, whose
// images no container uses.
func unused(ctx context.Context, e Engine, repo, version string) ([]string, error) {
	images, err := e.ImageList(ctx, image.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list the images: %w", err)
	}
	containers, err := e.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list the containers: %w", err)
	}
	// Docker and Podman do not agree on the prefix.
	id := func(s string) string { return strings.TrimPrefix(s, "sha256:") }
	used := map[string]bool{}
	for _, c := range containers {
		if c.ImageID == "" {
			return nil, fmt.Errorf("the engine did not say which image container %s uses", c.ID)
		}
		used[id(c.ImageID)] = true
	}
	var out []string
	for _, i := range images {
		if used[id(i.ID)] {
			continue
		}
		for _, ref := range i.RepoTags {
			if name, tag, ok := releaseRef(ref); ok && name == repo && agentapi.Older(tag, version) {
				out = append(out, ref)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// layers is what the engine's image layers take, or -1 if it does not say.
func layers(ctx context.Context, e Engine) int64 {
	usage, err := e.DiskUsage(ctx, types.DiskUsageOptions{Types: []types.DiskUsageObject{types.ImageObject}})
	if err != nil || usage.LayersSize <= 0 {
		return -1
	}
	return usage.LayersSize
}
