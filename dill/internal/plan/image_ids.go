package plan

import "context"

// oneReading asks for each local image once while one plan is computed, which
// changes nothing. A reference can name another image later, so nothing is kept
// between plans. A read that failed, or found no image, is made again.
type oneReading struct {
	Source
	ids map[[2]string]string // image and platform
}

func (r *oneReading) LocalImageID(ctx context.Context, image, platform string) (string, error) {
	key := [2]string{image, platform}
	if id := r.ids[key]; id != "" {
		return id, nil
	}
	id, err := r.Source.LocalImageID(ctx, image, platform)
	if err == nil && id != "" {
		if r.ids == nil {
			r.ids = map[[2]string]string{}
		}
		r.ids[key] = id
	}
	return id, err
}
