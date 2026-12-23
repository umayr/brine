package engine

import (
	"context"
	"slices"
	"strings"
)

// ImageInUse is the refusal of a removal that the engine answered with a
// conflict: it names the containers that use the image, by their stack or their
// own name. It is "" when none is found, or they cannot be listed.
func ImageInUse(ctx context.Context, list func(context.Context) ([]ContainerInfo, error), image string) string {
	containers, err := list(ctx)
	if err != nil {
		return ""
	}
	id := strings.TrimPrefix(image, "sha256:")
	var users []string
	for _, c := range containers {
		used := strings.TrimPrefix(c.ImageID, "sha256:")
		if c.Image != image && (len(id) < 12 || !strings.HasPrefix(used, id)) {
			continue
		}
		who := "container " + c.Name
		if c.Stack != "" {
			who = "stack " + c.Stack
		}
		users = append(users, who)
	}
	if len(users) == 0 {
		return ""
	}
	slices.Sort(users)
	return "The image is in use by " + strings.Join(slices.Compact(users), ", ") + ", so it was not removed. Remove the containers that use it first"
}
