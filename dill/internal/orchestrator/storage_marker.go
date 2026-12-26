package orchestrator

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/containers/podman/v5/pkg/bindings/containers"
	podmanvolumes "github.com/containers/podman/v5/pkg/bindings/volumes"

	"github.com/umayr/brine/dill/internal/config"
)

const (
	// markerReadTimeout bounds the read of one marker: storage that hangs must
	// not hold a deployment until its own timeout.
	markerReadTimeout = 20 * time.Second
	maxMarkerBytes    = 1024
)

// What a StorageFailure's workload is.
const (
	StorageOfService  = "service"
	StorageOfJob      = "job"
	StorageOfSnapshot = "snapshot of service"
)

// StorageFailure is one mount whose storage is not shown to be the expected one.
type StorageFailure struct {
	Kind     string // one of the constants above
	Workload string
	Type     string
	Source   string // the bind's source, or the volume's engine name
	Detail   string
	Remedy   string
	State    string // one of the constants below
}

// What was found where a marker should be.
const (
	StorageMissing    = "missing"
	StorageOther      = "other" // a marker with another ID
	StorageUnreadable = "unreadable"
)

// StorageError lists the mounts that did not hold the storage marker they are
// declared with. The workload was not created.
type StorageError struct{ Failures []StorageFailure }

func (e *StorageError) Error() string {
	text := make([]string, len(e.Failures))
	for i, f := range e.Failures {
		text[i] = fmt.Sprintf("%s %q: %s %s %s; %s", f.Kind, f.Workload, f.Type, f.Source, f.Detail, f.Remedy)
	}
	return strings.Join(text, "; ")
}

// openArchive reads a path in a mount of a container that need not run, as a tar
// stream. An absent path is errNoMarker.
type openArchive func(ctx context.Context, v config.VolumeMount, path string) (io.ReadCloser, error)

var (
	errNoMarker = errors.New("no such file")
	// Podman reads a volume with a device, such as an NFS export, only while a
	// container that runs has it mounted.
	errNotMounted = errors.New("not mounted")
)

// checkMarkers reads the markers the mounts of a created probe expect. What
// cannot be read has not been verified, so it fails too.
func checkMarkers(ctx context.Context, name, stack string, volumes []config.VolumeMount, open openArchive) error {
	var failed []StorageFailure
	for _, v := range volumes {
		if v.Expect == nil {
			continue
		}
		f := checkMarker(ctx, v, open)
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.Detail == "" {
			continue
		}
		f.Kind, f.Workload, f.Type, f.Source = StorageOfService, name, v.Type, v.Source
		if v.Type == "volume" {
			f.Source = v.EngineName(stack)
		}
		failed = append(failed, f)
	}
	if failed == nil {
		return nil
	}
	return &StorageError{Failures: failed}
}

func checkMarker(ctx context.Context, v config.VolumeMount, open openArchive) StorageFailure {
	ctx, cancel := context.WithTimeout(ctx, markerReadTimeout)
	defer cancel()
	file := v.Expect.File
	failed := func(state, detail, remedy string) StorageFailure {
		return StorageFailure{State: state, Detail: detail, Remedy: remedy}
	}
	id, err := readMarker(ctx, v, open)
	switch {
	case errors.Is(err, errNotMounted):
		return failed(StorageUnreadable, "is mounted by no container, and Podman cannot read it then", "mount the storage on the engine's host and use a folder on it instead of a volume")
	case errors.Is(err, errNoMarker) && v.Type == "volume":
		return failed(StorageMissing, "has no "+file, "check that it is the right volume, then write "+v.Expect.ID+" to "+file+" at its root")
	case errors.Is(err, errNoMarker):
		return failed(StorageMissing, "has no "+file, "mount the storage on the engine's host; if it is mounted, write "+v.Expect.ID+" to "+v.Source+"/"+file)
	case errors.Is(err, errNotMarker):
		return failed(StorageUnreadable, "has a "+file+" that is not a small regular file", "replace it with a file that holds "+v.Expect.ID)
	case ctx.Err() != nil:
		return failed(StorageUnreadable, "did not answer in time when its "+file+" was read", "check the storage on the engine's host")
	case err != nil:
		// One that is gone a moment after the engine listed it looks the same.
		return failed(StorageUnreadable, "has a "+file+" that could not be read", "check that the storage is still mounted, and that the engine can read the file, for example with mode 0644")
	case id != v.Expect.ID:
		// What it holds is not shown: it can be any file.
		return failed(StorageOther, "has a "+file+" with another ID than "+v.Expect.ID, "mount the right storage on the engine's host")
	}
	return StorageFailure{}
}

var errNotMarker = errors.New("not a marker file")

// readMarker returns the content of a small regular file. The engines differ in
// links: Docker returns the link, Podman may follow it inside the container.
func readMarker(ctx context.Context, v config.VolumeMount, open openArchive) (string, error) {
	name := path.Join(v.Target, v.Expect.File)
	r, err := open(ctx, v, name)
	if err != nil {
		return "", err
	}
	defer r.Close()
	archive := tar.NewReader(r)
	header, err := archive.Next()
	if err != nil {
		return "", err
	}
	if header.Typeflag != tar.TypeReg || header.Size > maxMarkerBytes || path.Base(header.Name) != path.Base(name) {
		return "", errNotMarker
	}
	b, err := io.ReadAll(io.LimitReader(archive, maxMarkerBytes))
	return strings.TrimSpace(string(b)), err
}

func (d *DockerEngine) openProbe(probe string) openArchive {
	return func(ctx context.Context, _ config.VolumeMount, path string) (io.ReadCloser, error) {
		r, _, err := d.cli.CopyFromContainer(ctx, probe, path)
		if cerrdefs.IsNotFound(err) {
			return nil, errNoMarker
		}
		return r, err
	}
}

func (p *PodmanEngine) openProbe(probe, stack string) openArchive {
	return func(ctx context.Context, m config.VolumeMount, path string) (io.ReadCloser, error) {
		r, w := io.Pipe()
		// Closing r ends the copy.
		copyTo, err := containers.CopyToArchive(p.operationContext(ctx), probe, path, w)
		if podmanNotFound(err) {
			if m.Type == "volume" {
				// The probe has an empty stand-in for a volume that does not exist.
				if v, err := podmanvolumes.Inspect(p.operationContext(ctx), m.EngineName(stack), nil); podmanNoVolume(err) {
					return nil, errNoMarker
				} else if err != nil {
					return nil, err
				} else if v.Options["device"] != "" && v.MountCount == 0 {
					return nil, errNotMounted
				}
			}
			return nil, errNoMarker
		}
		if err != nil {
			return nil, err
		}
		go func() { _ = w.CloseWithError(copyTo()) }()
		return r, nil
	}
}
