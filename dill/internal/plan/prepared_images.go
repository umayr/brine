package plan

import (
	"context"
	"fmt"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// CheckPreparedImages requires locally prepared immutable candidates before
// ordinary deployment can remove any container. It never acquires credentials
// or pulls an image. Unselected services and unchanged containers need no pull.
func CheckPreparedImages(ctx context.Context, p *Plan, selected map[string]*config.Service, engine interface {
	ImageExists(context.Context, string) (bool, error)
}) error {
	for _, c := range p.Changes {
		s := selected[c.Service]
		if (c.Kind != KindRecreate && c.Kind != KindCreate) || s == nil || s.PullPolicy != "never" || !strings.Contains(s.Image, "@sha256:") {
			continue
		}
		ok, err := engine.ImageExists(orchestrator.WithPlatform(ctx, s.Platform), s.ImageRef())
		if err != nil {
			return fmt.Errorf("verify prepared image for service %q: %w", c.Service, err)
		}
		if !ok {
			return fmt.Errorf("service %q: locked image not prepared on selected engine (pull policy never)", c.Service)
		}
	}
	return nil
}
