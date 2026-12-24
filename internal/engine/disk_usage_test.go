package engine

import (
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/build"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/volume"
)

func TestDiskUsageReportsOnlyWhatTheEngineDid(t *testing.T) {
	du := types.DiskUsage{
		LayersSize: 100,
		Images:     []*image.Summary{{}, {}},
		Containers: []*container.Summary{{State: "running", SizeRw: 1}, {State: "exited", SizeRw: 2}, {State: "created", SizeRw: 4}},
		Volumes:    []*volume.Volume{{UsageData: &volume.UsageData{Size: 8}}, {UsageData: &volume.UsageData{Size: -1}}},
		BuildCache: []*build.CacheRecord{{Size: 16}, {Size: 32, Shared: true}},
	}
	got := diskUsage(du, false)
	if *got.Images.Count != 2 || *got.Images.Bytes != 100 || *got.StoppedContainers.Count != 2 || *got.StoppedContainers.Bytes != 6 {
		t.Fatal(got)
	}
	if *got.Volumes.Count != 2 || got.Volumes.Bytes != nil || *got.BuildCache.Bytes != 16 {
		t.Fatal("volumes or cache", got)
	}
	// Podman answers an empty build cache whatever it holds.
	du.BuildCache = []*build.CacheRecord{}
	if got := diskUsage(du, true); got.BuildCache.Count != nil || got.BuildCache.Bytes != nil {
		t.Fatal("Podman's cache", got.BuildCache)
	}
	if got := diskUsage(types.DiskUsage{}, false); got.Images.Count != nil || got.Volumes.Count != nil || got.StoppedContainers.Count != nil {
		t.Fatal("an empty answer", got)
	}
}
