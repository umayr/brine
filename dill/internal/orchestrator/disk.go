package orchestrator

import (
	"fmt"
	"os"
)

// EngineDiskPath is a path on the filesystem that holds the data of an engine
// whose data folder is dataRoot, as this process sees it. In a container that
// is the container's own root, which the engine keeps beside its images and
// volumes, so nothing extra has to be mounted.
func EngineDiskPath(dataRoot string) string {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return "/"
		}
	}
	return dataRoot
}

// FreeSpace is what is free on the filesystem of path, and whether it could be
// read. A variable so that tests can fill a disk.
var FreeSpace = freeSpace

// The remedy of a disk that is too full.
const DiskRemedy = "Remove images that are not used, or free other space on this host, then try again."

// DiskShort looks at the engine's data disk before something is written to it.
// short says that fewer than minFree bytes are free, unknown that the free space
// could not be read, and text says either. All are zero when there is room or
// minFree is 0.
func DiskShort(dataRoot string, minFree int64) (short, unknown bool, text string) {
	if minFree <= 0 {
		return false, false, ""
	}
	free, ok := FreeSpace(EngineDiskPath(dataRoot))
	switch {
	case !ok:
		return false, true, "The free space of the engine's disk could not be read, so it was not checked."
	case free < uint64(minFree):
		return true, false, fmt.Sprintf("The engine's disk has %s free, and %s is needed.", gib(free), gib(uint64(minFree)))
	}
	return false, false, ""
}

// gib writes bytes with one decimal, rounded down so that too little never
// reads as enough.
func gib(n uint64) string { return fmt.Sprintf("%.1f GiB", float64(n*10>>30)/10) }
