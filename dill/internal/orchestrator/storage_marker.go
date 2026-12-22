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

	"github.com/containers/podman/v5/pkg/bindings/containers"
	"github.com/docker/docker/client"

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
}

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

// openArchive reads a path of a container that need not run, as a tar stream.
// An absent path is errNoMarker.
type openArchive func(ctx context.Context, path string) (io.ReadCloser, error)

var errNoMarker = errors.New("no such file")

// checkMarkers reads the markers the mounts of a created probe expect. What
// cannot be read has not been verified, so it fails too.
func checkMarkers(ctx context.Context, name, stack string, volumes []config.VolumeMount, open openArchive) error {
	var failed []StorageFailure
	for _, v := range volumes {
		if v.Expect == nil {
			continue
		}
		detail, remedy := checkMarker(ctx, v, open)
		if err := ctx.Err(); err != nil {
			return err
		}
		if detail == "" {
			continue
		}
		f := StorageFailure{Kind: StorageOfService, Workload: name, Type: v.Type, Source: v.Source, Detail: detail, Remedy: remedy}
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

func checkMarker(ctx context.Context, v config.VolumeMount, open openArchive) (detail, remedy string) {
	ctx, cancel := context.WithTimeout(ctx, markerReadTimeout)
	defer cancel()
	file := v.Expect.File
	id, err := readMarker(ctx, path.Join(v.Target, file), open)
	switch {
	case errors.Is(err, errNoMarker) && v.Type == "volume":
		return "has no " + file, "check that it is the right volume, then write " + v.Expect.ID + " to " + file + " at its root"
	case errors.Is(err, errNoMarker):
		return "has no " + file, "mount the storage on the engine's host; if it is mounted, write " + v.Expect.ID + " to " + v.Source + "/" + file
	case errors.Is(err, errNotMarker):
		return "has a " + file + " that is not a small regular file", "replace it with a file that holds " + v.Expect.ID
	case ctx.Err() != nil:
		return "did not answer in time when its " + file + " was read", "check the storage on the engine's host"
	case err != nil:
		// One that is gone a moment after the engine listed it looks the same.
		return "has a " + file + " that could not be read", "check that the storage is still mounted, and that the engine can read the file, for example with mode 0644"
	case id != v.Expect.ID:
		// What it holds is not shown: it can be any file.
		return "has a " + file + " with another ID than " + v.Expect.ID, "mount the right storage on the engine's host"
	}
	return "", ""
}

var errNotMarker = errors.New("not a marker file")

// readMarker returns the content of a small regular file. The engines differ in
// links: Docker returns the link, Podman may follow it inside the container.
func readMarker(ctx context.Context, name string, open openArchive) (string, error) {
	r, err := open(ctx, name)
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
	return func(ctx context.Context, path string) (io.ReadCloser, error) {
		r, _, err := d.cli.CopyFromContainer(ctx, probe, path)
		if client.IsErrNotFound(err) {
			return nil, errNoMarker
		}
		return r, err
	}
}

func (p *PodmanEngine) openProbe(probe string) openArchive {
	return func(ctx context.Context, path string) (io.ReadCloser, error) {
		r, w := io.Pipe()
		// Closing r ends the copy.
		copyTo, err := containers.CopyToArchive(p.operationContext(ctx), probe, path, w)
		if podmanNotFound(err) {
			return nil, errNoMarker
		}
		if err != nil {
			return nil, err
		}
		go func() { _ = w.CloseWithError(copyTo()) }()
		return r, nil
	}
}
