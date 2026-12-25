package host

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/datareader"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Looking into a stack's data changes nothing. What can be opened is what the
// stack's containers have mounted now: volumes, and folders in BindRoot. A helper
// container of a move reads it, one at a time for a stack, and never while a
// move copies.

// FilesStall is how long a listing or a read may go without moving anything.
const FilesStall = time.Minute

// filesStall is shorter in tests.
var filesStall = FilesStall

// The limits of the container that reads.
const (
	filesMemory    = 256 << 20
	filesProcesses = 64
)

// The kinds of a [FileEntry].
const (
	FileKindFile   = datareader.File
	FileKindFolder = datareader.Folder
	FileKindLink   = datareader.Link
	FileKindPipe   = datareader.Pipe
	FileKindSocket = datareader.Socket
	FileKindDevice = datareader.Device
)

// FilePlace is a volume or folder that the stack's containers have mounted.
type FilePlace struct {
	Kind ResourceKind // Volume or Folder
	// Name is the engine's of a volume, and a path in BindRoot of a folder.
	Name string
	// Unnamed is a volume the engine made without a name.
	Unnamed bool
	Mounts  []FileMount
	// Closed says why it cannot be opened.
	Closed string
}

// FileMount is where a service has a [FilePlace].
type FileMount struct{ Service, Target string }

// FileRef names a file or folder in a [FilePlace]. The empty Path is the place
// itself. Its parts are separated by slashes; none may be "..", and any bytes are
// taken otherwise.
type FileRef struct {
	Stack, BindRoot string
	Kind            ResourceKind
	Name            string
	Path            string
}

// FileEntry is a file as it is on disk. Name and Target can hold any byte but a
// zero.
type FileEntry struct {
	Name, Kind string
	Size       uint64 // of a file
	Modified   time.Time
	Target     string // of a link, which is never followed
}

// FilePlaces lists what a stack's containers have mounted, stopped ones too.
// bindRoot is the stack's own folder; what is bound from elsewhere, such as the
// engine's socket or a secret file, is left out, as are single files.
func (h *Host) FilePlaces(ctx context.Context, stack, bindRoot string) ([]FilePlace, error) {
	c, err := h.openMove(ctx, stack, false, false)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return c.places(ctx, bindRoot)
}

func (c *moveCall) places(ctx context.Context, bindRoot string) ([]FilePlace, error) {
	names, err := c.containers(ctx)
	if err != nil {
		return nil, planError(ctx, err, nil)
	}
	var root *os.Root
	if bindRoot != "" {
		if root, err = os.OpenRoot(bindRoot); err == nil {
			defer root.Close()
		}
	}
	var out []FilePlace
	for _, name := range names {
		live, err := c.engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, planError(ctx, err, nil)
		}
		for _, m := range live.Volumes {
			place := FilePlace{Kind: Volume, Name: m.Source}
			if m.Type == "bind" {
				// An engine in a virtual machine reports the machine's own folders under /host_mnt.
				rel, ok := within(bindRoot, strings.TrimPrefix(m.Source, "/host_mnt"))
				if !ok || root == nil {
					continue
				}
				place.Kind, place.Name = Folder, rel
			} else if m.Type != "volume" {
				continue
			}
			i := slices.IndexFunc(out, func(p FilePlace) bool { return p.Kind == place.Kind && p.Name == place.Name })
			if i < 0 {
				var there bool
				if place.Kind == Folder {
					place.Closed, there = closedFolder(root, place.Name)
				} else if place.Closed, there, err = c.closedVolume(ctx, place.Name); err != nil {
					return nil, planError(ctx, err, nil)
				}
				if !there {
					continue
				}
				i, out = len(out), append(out, place)
			}
			for _, a := range live.AnonymousVolumes {
				out[i].Unnamed = out[i].Unnamed || place.Kind == Volume && a.Source == place.Name
			}
			mount := FileMount{Service: cmp.Or(live.SystemLabels["dill.service"], name), Target: m.Target}
			if !slices.Contains(out[i].Mounts, mount) {
				out[i].Mounts = append(out[i].Mounts, mount)
			}
		}
	}
	slices.SortFunc(out, func(a, b FilePlace) int {
		return cmp.Or(-cmp.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name)) // volumes first
	})
	return out, nil
}

// closedFolder says why a folder is not opened, and whether it is a folder at all.
func closedFolder(root *os.Root, rel string) (closed string, there bool) {
	info, err := plain(root, rel)
	switch {
	case errors.Is(err, errLinked):
		return "there is a link on the way to it", true
	case errors.Is(err, os.ErrNotExist):
		return "it is not there", true
	case err != nil:
		return "it cannot be read", true
	}
	return "", info.IsDir()
}

// closedVolume says why a volume is not opened. One with options can be any
// folder of the host, or another machine's.
func (c *moveCall) closedVolume(ctx context.Context, name string) (closed string, there bool, err error) {
	v, err := c.engine.VolumeState(ctx, name)
	switch {
	case err != nil:
		return "", false, err
	case v == nil:
		return "it is not there", true, nil
	case v.Driver != "local" || len(v.Options) > 0:
		return "it is not a plain local volume", true, nil
	}
	return "", true, nil
}

// ListFiles lists a folder by name, and says whether there is more than it lists.
func (h *Host) ListFiles(ctx context.Context, ref FileRef) (entries []FileEntry, more bool, err error) {
	var out bytes.Buffer
	if err := h.readFiles(ctx, ref, datareader.ListCommand, &out); err != nil {
		return nil, false, err
	}
	var listing datareader.Listing
	if json.Unmarshal(out.Bytes(), &listing) != nil {
		return nil, false, moveError(ReasonReadFailed, "the list of files cannot be read")
	}
	for _, e := range listing.Entries {
		entries = append(entries, fileEntry(e))
	}
	return entries, listing.More, nil
}

func fileEntry(e datareader.Entry) FileEntry {
	return FileEntry{Name: string(e.Name), Kind: e.Kind, Size: uint64(e.Size), Modified: time.Unix(e.Modified, 0), Target: string(e.Target)}
}

// ReadFile writes a file to w, or a folder as a tar archive. begin is called
// before that with what it is; the size of an archive is not known. A file over
// limit is refused before begin, and an archive ends in an error when it gets
// there. All of it was written only if there is no error.
func (h *Host) ReadFile(ctx context.Context, ref FileRef, limit uint64, begin func(FileEntry) error, w io.Writer) error {
	name := path.Base(ref.Path)
	if ref.Path == "" {
		if name = path.Base(ref.Name); name == "." {
			name = ref.Stack
		}
	}
	var head []byte
	begun := false
	return h.readFiles(ctx, ref, func(path string) []string { return datareader.ReadCommand(path, name, limit) }, writerFunc(func(p []byte) (int, error) {
		rest := p
		if !begun {
			line, after, whole := bytes.Cut(p, []byte("\n"))
			head = append(head, line...)
			if !whole {
				return len(p), nil
			}
			var e datareader.Entry
			if json.Unmarshal(head, &e) != nil {
				return 0, moveError(ReasonReadFailed, "the file cannot be read")
			}
			if err := begin(fileEntry(e)); err != nil {
				return 0, err
			}
			rest, begun = after, true
		}
		if len(rest) > 0 {
			if _, err := w.Write(rest); err != nil {
				return 0, err
			}
		}
		return len(p), nil
	}))
}

// readFiles runs the command for ref's path in a helper that has the place
// mounted. A folder is reached from BindRoot in the helper, without following a
// link: what the stack's containers do meanwhile cannot lead it elsewhere.
func (h *Host) readFiles(ctx context.Context, ref FileRef, command func(path string) []string, w io.Writer) error {
	if _, err := datareader.Split(ref.Path); err != nil {
		return moveError(ReasonInvalidRequest, "%v", err)
	}
	c, err := h.openMove(ctx, ref.Stack, false, true)
	if err != nil {
		return err
	}
	defer c.close()
	places, err := c.places(ctx, ref.BindRoot)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(places, func(p FilePlace) bool { return p.Kind == ref.Kind && p.Name == ref.Name })
	if i < 0 {
		return moveError(ReasonNotFound, "no container of the stack has it mounted")
	}
	if places[i].Closed != "" {
		return moveError(ReasonFileRefused, "%s", places[i].Closed)
	}
	image, err := c.helperImage(ctx)
	if err != nil {
		var missing *missingImage
		if errors.As(err, &missing) {
			return moveError(ReasonImageUnavailable, "the image %s, which reads the data, is not on this host", missing.name)
		}
		return err
	}
	inside := ref.Path
	mount := orchestrator.HelperMount{Volume: ref.Name, Target: "/data", ReadOnly: true}
	if ref.Kind == Folder {
		mount.Volume, mount.Folder = "", ref.BindRoot
		if inside = path.Join(ref.Name, ref.Path); inside == "." {
			inside = ""
		}
	}
	p, stop := watch(ctx, filesStall)
	defer stop()
	return readError(ctx, c.engine.RunHelper(p.ctx, orchestrator.HelperSpec{Stack: c.stack, Name: helperName(c.stack), Image: image, Command: command(inside),
		CapAdd: moveReaderCaps, Mounts: []orchestrator.HelperMount{mount}, Memory: filesMemory, Processes: filesProcesses}, nil, p.writer(w)))
}

// readError gives a failed read its reason.
func readError(ctx context.Context, err error) error {
	var failure *Error
	var ended *orchestrator.HelperError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, errStalled):
		return moveError(ReasonReadFailed, "nothing moved for %s", filesStall)
	case ctx.Err() != nil:
		return contextError(ctx)
	case errors.As(err, &ended):
		if refusal := datareader.RefusalOf(ended.ExitCode); refusal == datareader.ErrNotFound {
			return moveError(ReasonNotFound, "%s", refusal.Text)
		} else if refusal != nil {
			return moveError(ReasonFileRefused, "%s", refusal.Text)
		}
	}
	return moveError(ReasonReadFailed, "%v", err)
}
