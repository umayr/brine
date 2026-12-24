package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/docker/docker/api/types"
)

// Amount is how many of something there are and how much disk they take. A nil
// field is what the engine did not report, never zero.
type Amount struct {
	Count, Bytes *int64
}

// DiskUsage is what takes up an engine's disk, as its own disk usage call says.
// Images share layers, so their sizes do not add up to what removing frees.
type DiskUsage struct {
	Images, StoppedContainers, Volumes, BuildCache Amount
}

// DiskUsageReader reads an engine's disk usage, which is slow on a big engine.
type DiskUsageReader interface {
	// podman says the engine is Podman, whose answer has no build cache.
	ReadDiskUsage(ctx context.Context, podman bool) (DiskUsage, error)
}

func (e *DockerEngine) ReadDiskUsage(ctx context.Context, podman bool) (DiskUsage, error) {
	du, err := e.cli.DiskUsage(ctx, types.DiskUsageOptions{})
	if err != nil {
		return DiskUsage{}, fmt.Errorf("disk usage: %w", err)
	}
	return diskUsage(du, podman), nil
}

func diskUsage(du types.DiskUsage, podman bool) DiskUsage {
	var out DiskUsage
	if du.Images != nil {
		count := int64(len(du.Images))
		out.Images.Count = &count
		if size := du.LayersSize; size > 0 || count == 0 {
			out.Images.Bytes = &size
		}
	}
	if du.Containers != nil {
		var count, size int64
		for _, c := range du.Containers {
			switch c.State {
			case "running", "paused", "restarting", "removing":
			default:
				count, size = count+1, size+c.SizeRw
			}
		}
		out.StoppedContainers = Amount{&count, &size}
	}
	if du.Volumes != nil {
		count, size, known := int64(len(du.Volumes)), int64(0), true
		for _, v := range du.Volumes {
			if v.UsageData == nil || v.UsageData.Size < 0 {
				known = false
				break
			}
			size += v.UsageData.Size
		}
		out.Volumes.Count = &count
		if known {
			out.Volumes.Bytes = &size
		}
	}
	if du.BuildCache != nil && !podman {
		count, size := int64(len(du.BuildCache)), int64(0)
		for _, c := range du.BuildCache {
			if !c.Shared {
				size += c.Size
			}
		}
		out.BuildCache = Amount{&count, &size}
	}
	return out
}

func (g *LifecycleGuard) ReadDiskUsage(ctx context.Context, podman bool) (DiskUsage, error) {
	if r, ok := g.Engine.(DiskUsageReader); ok {
		return r.ReadDiskUsage(ctx, podman)
	}
	return DiskUsage{}, errors.New("this engine does not report its disk usage")
}
