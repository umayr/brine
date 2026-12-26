// Package datareader lists and reads the files of a volume or data folder. It
// runs inside a helper container, as "dill read-data", and never follows a link:
// each part of a path is opened by itself, in the folder before it. The other
// side, which starts the helper, is in dill/host.
package datareader

import (
	"archive/tar"
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Command is the argument of dill that runs [Main]. It is not for people.
const Command = "read-data"

// MaxEntries is how many entries of a folder a listing has at most.
const MaxEntries = 1000

// The kinds of an [Entry].
const (
	File   = "file"
	Folder = "folder"
	Link   = "link"
	Pipe   = "pipe"
	Socket = "socket"
	Device = "device"
)

// Entry is one file. Names are bytes: a file system takes almost any.
type Entry struct {
	Name     []byte `json:"name"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`     // of a file: its length, holes included
	Modified int64  `json:"modified"` // seconds since 1970
	Target   []byte `json:"target,omitempty"`
}

// Listing is a folder: the first [MaxEntries] by name, and whether there are more.
type Listing struct {
	Entries []Entry `json:"entries"`
	More    bool    `json:"more"`
}

// Refusal is a path that is not read. Its code is the exit code of the helper.
type Refusal struct {
	Code int
	Text string
}

func (r *Refusal) Error() string { return r.Text }

var (
	ErrNotFound = &Refusal{10, "it is not there"}
	ErrLink     = &Refusal{11, "it is a link, or behind one, and links are not opened"}
	ErrSpecial  = &Refusal{12, "it is not a file or folder"}
	ErrTooLarge = &Refusal{13, "it is larger than the limit"}
	ErrChanged  = &Refusal{14, "it changed while it was read"}
	ErrPath     = &Refusal{15, "the path is not one of a file in it"}
)

// RefusalOf returns the refusal that a helper's exit code stands for, or nil.
func RefusalOf(code int64) *Refusal {
	for _, r := range []*Refusal{ErrNotFound, ErrLink, ErrSpecial, ErrTooLarge, ErrChanged, ErrPath} {
		if int64(r.Code) == code {
			return r
		}
	}
	return nil
}

// Split takes a path apart. The empty path is the volume or folder itself.
func Split(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.Contains(part, "\x00") {
			return nil, ErrPath
		}
	}
	return parts, nil
}

// ListCommand and ReadCommand are the commands of the helper. A path can hold
// bytes that are no text, which the engines' APIs do not pass on, so it is
// encoded.
func ListCommand(path string) []string {
	return []string{"dill", Command, "list", encode(path)}
}

// ReadCommand reads a file, or a folder as a tar archive in which it has the
// name given, up to limit bytes.
func ReadCommand(path, name string, limit uint64) []string {
	return []string{"dill", Command, "read", encode(path), encode(name), strconv.FormatUint(limit, 10)}
}

func encode(text string) string { return "=" + base64.RawURLEncoding.EncodeToString([]byte(text)) }

func decode(arg string) (string, error) {
	text, ok := strings.CutPrefix(arg, "=")
	data, err := base64.RawURLEncoding.DecodeString(text)
	if !ok || err != nil {
		return "", ErrPath
	}
	return string(data), nil
}

// Main runs the command with what follows its name and returns the exit code.
// root is the volume or folder. Listing writes a [Listing] in JSON. Reading
// writes an [Entry] in JSON on a line of its own, then the file or the archive:
// it is whole only if the code is 0.
func Main(root string, args []string, stdout, stderr io.Writer) int {
	out := bufio.NewWriterSize(stdout, 256<<10)
	err := run(root, args, out)
	if err == nil {
		err = out.Flush()
	}
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, err)
	if refusal, ok := errors.AsType[*Refusal](err); ok {
		return refusal.Code
	}
	return 1
}

func run(root string, args []string, out io.Writer) error {
	switch {
	case len(args) == 2 && args[0] == "list":
		path, err := decode(args[1])
		if err != nil {
			return err
		}
		listing, err := list(root, path)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(listing)
	case len(args) == 4 && args[0] == "read":
		path, err := decode(args[1])
		if err != nil {
			return err
		}
		name, err := decode(args[2])
		if err != nil {
			return err
		}
		limit, err := strconv.ParseInt(args[3], 10, 64)
		if err != nil {
			return err
		}
		return read(root, path, name, limit, out)
	}
	return errors.New("this command is run by Dill itself, to read a stack's data")
}

// openat opens name in the folder dir, and never what a link points at.
// O_NONBLOCK keeps a pipe that was put there meanwhile from holding it up.
func openat(dir int, name string, flags int) (int, error) {
	for {
		fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
		if err != unix.EINTR {
			return fd, reason(err)
		}
	}
}

// reason names what the kernel says of a path.
func reason(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case err == unix.ELOOP:
		return ErrLink
	case err == unix.ENOTDIR:
		return ErrSpecial
	}
	return err
}

// folder opens the folder that parts lead to from root.
func folder(root string, parts []string) (*os.File, error) {
	fd, err := openat(unix.AT_FDCWD, root, unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		next, err := openat(fd, part, unix.O_DIRECTORY)
		if err != nil {
			// Linux says of a link that it is no folder.
			if e, statErr := stat(fd, part); statErr == nil && e.Kind == Link {
				err = ErrLink
			}
			_ = unix.Close(fd)
			return nil, err
		}
		_ = unix.Close(fd)
		fd = next
	}
	return os.NewFile(uintptr(fd), "folder"), nil
}

type entry struct {
	Entry
	stat unix.Stat_t
}

func entryOf(name string, st unix.Stat_t) entry {
	e := entry{Entry{Name: []byte(name), Kind: Device, Modified: st.Mtim.Sec}, st}
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFREG:
		e.Kind, e.Size = File, st.Size
	case unix.S_IFDIR:
		e.Kind = Folder
	case unix.S_IFLNK:
		e.Kind = Link
	case unix.S_IFIFO:
		e.Kind = Pipe
	case unix.S_IFSOCK:
		e.Kind = Socket
	}
	return e
}

// stat describes name in the folder dir, a link as itself.
func stat(dir int, name string) (entry, error) {
	var st unix.Stat_t
	if err := unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return entry{}, reason(err)
	}
	e := entryOf(name, st)
	if e.Kind == Link {
		target := make([]byte, unix.PathMax)
		n, err := unix.Readlinkat(dir, name, target)
		if err != nil {
			return entry{}, reason(err)
		}
		e.Target = target[:n]
	}
	return e, nil
}

func list(root, path string) (Listing, error) {
	parts, err := Split(path)
	if err != nil {
		return Listing{}, err
	}
	dir, err := folder(root, parts)
	if err != nil {
		return Listing{}, err
	}
	defer dir.Close()
	out := Listing{Entries: []Entry{}}
	// Only the first names are kept, however many there are.
	var names []string
	first := func() {
		slices.Sort(names)
		if len(names) > MaxEntries {
			names, out.More = names[:MaxEntries], true
		}
	}
	for {
		some, err := dir.Readdirnames(MaxEntries)
		names = append(names, some...)
		first()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Listing{}, err
		}
	}
	for _, name := range names {
		e, err := stat(int(dir.Fd()), name)
		if errors.Is(err, ErrNotFound) {
			continue // deleted meanwhile
		}
		if err != nil {
			return Listing{}, err
		}
		out.Entries = append(out.Entries, e.Entry)
	}
	return out, nil
}

func read(root, path, name string, limit int64, out io.Writer) error {
	parts, err := Split(path)
	if err != nil {
		return err
	}
	begin := func(e Entry) error {
		e.Name = []byte(name)
		return json.NewEncoder(out).Encode(e)
	}
	if len(parts) > 0 {
		dir, err := folder(root, parts[:len(parts)-1])
		if err != nil {
			return err
		}
		defer dir.Close()
		last := parts[len(parts)-1]
		e, err := stat(int(dir.Fd()), last)
		switch {
		case err != nil:
			return err
		case e.Kind == Link:
			return ErrLink
		case e.Kind == File:
			f, e, err := open(dir, last)
			if err != nil {
				return err
			}
			defer f.Close()
			if e.Size > limit {
				return ErrTooLarge
			}
			if err := begin(e.Entry); err != nil {
				return err
			}
			return whole(out, f, e.Size)
		case e.Kind != Folder:
			return ErrSpecial
		}
	}
	dir, err := folder(root, parts)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := begin(Entry{Kind: Folder}); err != nil {
		return err
	}
	a := &archive{left: limit, out: out}
	a.tar = tar.NewWriter(a)
	if err := a.folder(dir, name); err != nil {
		return err
	}
	return a.tar.Close()
}

// open opens a file, and says what it is once it is open.
func open(dir *os.File, name string) (*os.File, entry, error) {
	fd, err := openat(int(dir.Fd()), name, 0)
	if err != nil {
		return nil, entry{}, err
	}
	f := os.NewFile(uintptr(fd), "file")
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, entry{}, err
	}
	e := entryOf(name, st)
	if e.Kind != File {
		f.Close()
		return nil, entry{}, ErrChanged
	}
	return f, e, nil
}

// whole copies the size bytes a file had when it was opened. What is written to
// it since is left out; one that got shorter is an error.
func whole(out io.Writer, f io.Reader, size int64) error {
	n, err := io.CopyN(out, f, size)
	if err == io.EOF && n < size {
		return ErrChanged
	}
	return err
}

// archive is a tar archive of a folder, which ends in an error at its limit.
type archive struct {
	tar  *tar.Writer
	out  io.Writer
	left int64
}

func (a *archive) Write(p []byte) (int, error) {
	if a.left -= int64(len(p)); a.left < 0 {
		return 0, ErrTooLarge
	}
	return a.out.Write(p)
}

// folder adds a folder with all that is in it. Sockets and devices are left out,
// as is what is deleted meanwhile.
func (a *archive) folder(dir *os.File, name string) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return err
	}
	if err := a.header(entryOf(name, st), name); err != nil {
		return err
	}
	for {
		names, end := dir.Readdirnames(1000)
		for _, inside := range names {
			if err := a.add(dir, inside, name+"/"+inside); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		if end == io.EOF {
			return nil
		}
		if end != nil {
			return end
		}
	}
}

func (a *archive) add(dir *os.File, name, path string) error {
	e, err := stat(int(dir.Fd()), name)
	if err != nil {
		return err
	}
	switch e.Kind {
	case Folder:
		fd, err := openat(int(dir.Fd()), name, unix.O_DIRECTORY)
		if err != nil {
			return changed(err)
		}
		inside := os.NewFile(uintptr(fd), "folder")
		defer inside.Close()
		return a.folder(inside, path)
	case File:
		f, e, err := open(dir, name)
		if err != nil {
			return changed(err)
		}
		defer f.Close()
		if e.Size > a.left {
			return ErrTooLarge
		}
		if err := a.header(e, path); err != nil {
			return err
		}
		return whole(a.tar, f, e.Size)
	case Link, Pipe:
		return a.header(e, path)
	}
	return nil
}

// changed is for what was a file or folder a moment ago.
func changed(err error) error {
	if errors.Is(err, ErrLink) || errors.Is(err, ErrSpecial) {
		return ErrChanged
	}
	return err
}

func (a *archive) header(e entry, path string) error {
	h := &tar.Header{Format: tar.FormatPAX, Name: path, Mode: int64(e.stat.Mode) & 0o7777, Uid: int(e.stat.Uid), Gid: int(e.stat.Gid),
		ModTime: time.Unix(e.Modified, 0), Size: e.Size, Linkname: string(e.Target)}
	switch e.Kind {
	case File:
		h.Typeflag = tar.TypeReg
	case Folder:
		h.Typeflag, h.Name = tar.TypeDir, path+"/"
	case Link:
		h.Typeflag = tar.TypeSymlink
	case Pipe:
		h.Typeflag = tar.TypeFifo
	}
	return a.tar.WriteHeader(h)
}
