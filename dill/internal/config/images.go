package config

// ImageRef is an image a recipe names, and the platform it names it for.
type ImageRef struct {
	Reference string `json:"reference"`
	Platform  string `json:"platform,omitempty"`
}

// ImageRefs is every image the recipe names, in any place. A new field that
// names an image belongs here.
func (c *DillConfig) ImageRefs() []ImageRef {
	var out []ImageRef
	add := func(platform string, refs ...string) {
		for _, ref := range refs {
			if ref != "" {
				out = append(out, ImageRef{ref, platform})
			}
		}
	}
	for _, s := range c.Services {
		if s == nil {
			continue
		}
		add(s.Platform, s.Image, s.PinnedImage)
		if s.Snapshot != nil {
			add(s.Platform, s.Snapshot.Image)
		}
	}
	for _, j := range c.Jobs {
		if j != nil {
			add("", j.Image, j.PinnedImage)
		}
	}
	return out
}
