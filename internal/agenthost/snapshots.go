package agenthost

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/durable"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// Limits on one upload. A project is source files, not images or data.
const (
	maxArchiveBytes  = 1 << 30
	maxUnpackedBytes = 2 << 30
	maxArchiveFiles  = 200_000
	maxNameBytes     = 4096
	maxUploads       = 2
	// maxSnapshotCopies bounds the folders kept for one upload whose earlier
	// folders were written into.
	maxSnapshotCopies = 20
)

var snapshotPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// validStack is Brine's rule for a stack's name.
func validStack(name string) bool { return store.ValidateStackName(name) == nil }

// snapshotPath is the folder of a snapshot of a stack, and that of the project in
// it. The snapshot must exist and belong to the stack, so a request can name
// nothing else on the host.
func (d *Deploying) snapshotPath(stack, id string) (dir, project string, err error) {
	if !validStack(stack) {
		return "", "", agentapi.NewError(agentapi.ReasonInvalidArgument, "the stack name is not valid")
	}
	if !snapshotPattern.MatchString(id) {
		return "", "", agentapi.NewError(agentapi.ReasonInvalidArgument, "the snapshot ID is not valid")
	}
	dir = filepath.Join(d.Snapshots, stack, id)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", "", agentapi.NewError(agentapi.ReasonNotFound, "that snapshot does not exist for this stack")
	}
	// A snapshot whose record is gone says nothing of a folder in it.
	meta, err := readMeta(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", agentapi.NewError(agentapi.ReasonInternal, "the agent cannot read the record of that snapshot")
	}
	return dir, filepath.Join(dir, filepath.FromSlash(meta.Folder)), nil
}

// snapshotMeta is kept beside a snapshot, not in it, so that the project stays
// exactly what was uploaded.
type snapshotMeta struct {
	Digest   string    `json:"digest"`
	Files    uint32    `json:"files"`
	Bytes    uint64    `json:"bytes"`
	Uploaded time.Time `json:"uploaded"`
	// Folder is the project's path in the snapshot, when that holds modules of its
	// repository as well.
	Folder string `json:"folder,omitempty"`
}

// stackState says which snapshots a stack needs kept: the one its last deploy
// that changed anything used, and those of requests that are running.
type stackState struct {
	Current string            `json:"current,omitempty"`
	Pending map[string]string `json:"pending,omitempty"` // request ID to snapshot ID
}

func (s *Service) UploadProject(stream agentapi.HostService_UploadProjectServer) error {
	d, err := s.deployer()
	if err != nil {
		return err
	}
	if err := s.stopping(); err != nil {
		return err
	}
	release, ok := s.deploying.uploads.take(maxUploads)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, "the host is busy with other uploads; try again")
	}
	defer release()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	stack := first.GetBegin().GetStack()
	if first.GetBegin() == nil || !validStack(stack) {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "an upload starts with a valid stack name")
	}
	incoming := filepath.Join(d.Snapshots, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	archive, err := os.CreateTemp(incoming, "archive-*")
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	digest, err := receive(archive, maxArchiveBytes, func() (archivePart, error) { return stream.Recv() })
	if err != nil {
		return err
	}

	stackDir := filepath.Join(d.Snapshots, stack)
	if err := os.MkdirAll(stackDir, 0o700); err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}

	s.deploying.snapshot.Lock()
	defer s.deploying.snapshot.Unlock()
	staging, err := os.MkdirTemp(incoming, "unpack-*")
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	defer os.RemoveAll(staging)
	files, size, folder, err := unpack(archive, staging)
	if err != nil {
		return err
	}
	meta := snapshotMeta{Digest: hex.EncodeToString(digest), Files: files, Bytes: size, Uploaded: time.Now().UTC(), Folder: folder}
	// The same project again is the same snapshot, but only while its folder
	// still holds exactly what was uploaded: a container bound into it may have
	// written there. Such a folder is never removed or reused. The project
	// goes into a folder of its own instead.
	staged, err := readStaged(staging)
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	for n := 0; ; n++ {
		id := snapshotID(stack, digest, n)
		final := filepath.Join(stackDir, id)
		stored, err := readMeta(final)
		switch {
		case err == nil:
			if matchesStaged(staged, final) {
				return stream.SendAndClose(snapshotResponse(id, stored))
			}
			continue
		case errors.Is(err, errDamagedMeta):
			// Cut off by a power loss. The same project in a folder that still
			// holds exactly it gets its metadata again; a folder that differs
			// may be in use, and is left alone.
			if !matchesStaged(staged, final) {
				continue
			}
			if err := writeJSON(final+".json", meta); err != nil {
				return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
			}
			return stream.SendAndClose(snapshotResponse(id, meta))
		case !errors.Is(err, fs.ErrNotExist):
			// Not knowing what is there is not the same as nothing being there.
			return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot read a stored snapshot")
		}
		if n >= maxSnapshotCopies {
			return agentapi.NewError(agentapi.ReasonLimitExceeded, "this project has been stored too many times with changes made inside it")
		}
		// Nothing is stored under this ID, or a leftover without its metadata,
		// which is a failed upload of the same bytes.
		if err := os.RemoveAll(final); err != nil {
			return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
		}
		if err := os.Rename(staging, final); err != nil {
			return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
		}
		if err := writeJSON(final+".json", meta); err != nil {
			_ = os.RemoveAll(final)
			return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
		}
		return stream.SendAndClose(snapshotResponse(id, meta))
	}
}

// archivePart is what follows the start of an upload.
type archivePart interface {
	GetChunk() []byte
	GetEnd() *agentapi.UploadEnd
}

// receive writes an archive to file, checks it against the digest that ends it
// and returns that, with the file at its start.
func receive(file *os.File, limit int, next func() (archivePart, error)) ([]byte, error) {
	hash, total := sha256.New(), 0
	var want []byte
	for want == nil {
		message, err := next()
		if errors.Is(err, io.EOF) {
			return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the upload ended without its digest")
		}
		if err != nil {
			return nil, err
		}
		switch {
		case message.GetEnd() != nil:
			want = message.GetEnd().GetSha256()
			if len(want) != sha256.Size {
				return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the digest is not a SHA-256")
			}
		case message.GetChunk() != nil:
			if total += len(message.GetChunk()); total > limit {
				return nil, agentapi.NewError(agentapi.ReasonLimitExceeded, "the project is too large")
			}
			hash.Write(message.GetChunk())
			if _, err := file.Write(message.GetChunk()); err != nil {
				return nil, agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
			}
		default:
			return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "an upload has one start, chunks and one end")
		}
	}
	digest := hash.Sum(nil)
	if string(digest) != string(want) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "what arrived is not what was sent")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	return digest, nil
}

// snapshotID names the n-th folder of one upload of a stack. The first is
// named by the upload alone.
func snapshotID(stack string, digest []byte, n int) string {
	key := stack + "\x00" + hex.EncodeToString(digest)
	if n > 0 {
		key += "\x00" + strconv.Itoa(n)
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

// treeEntry is what a stored folder must match of one path: the whole mode
// (type, permissions, setgid and sticky bits), and for a file its contents.
type treeEntry struct {
	mode fs.FileMode
	link string
	sum  [sha256.Size]byte
}

// readStaged lists the freshly unpacked folder. It is the one side whose
// errors are the agent's own.
func readStaged(dir string) (map[string]treeEntry, error) {
	out := map[string]treeEntry{}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		entry := treeEntry{mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			if entry.sum, err = fileSum(root, rel); err != nil {
				return err
			}
		case info.Mode()&fs.ModeSymlink != 0:
			if entry.link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		out[rel] = entry
		return nil
	})
	return out, err
}

var errDiffers = errors.New("differs")

// matchesStaged is whether a stored folder holds exactly the staged files,
// folders and links. It walks the stored side and stops at the first thing
// that is not in the staged tree or differs, so it never descends into data a
// container made, and anything it cannot read counts as a difference.
func matchesStaged(want map[string]treeEntry, stored string) bool {
	root, err := os.OpenRoot(stored)
	if err != nil {
		return false
	}
	defer root.Close()
	seen := 0
	err = filepath.WalkDir(stored, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return errDiffers
		}
		rel, err := filepath.Rel(stored, p)
		if err != nil {
			return errDiffers
		}
		if rel == "." {
			return nil
		}
		expected, ok := want[rel]
		info, err := e.Info()
		if !ok || err != nil || info.Mode() != expected.mode {
			return errDiffers
		}
		seen++
		switch {
		case info.Mode().IsRegular():
			// A file with another name for it may change from elsewhere.
			if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Nlink > 1 {
				return errDiffers
			}
			if sum, err := fileSum(root, rel); err != nil || sum != expected.sum {
				return errDiffers
			}
		case info.Mode()&fs.ModeSymlink != 0:
			if link, err := os.Readlink(p); err != nil || link != expected.link {
				return errDiffers
			}
		}
		return nil
	})
	return err == nil && seen == len(want)
}

// fileSum hashes a regular file. It opens without blocking, so that a pipe put
// in place of the file cannot hang the agent, and checks the type once open.
func fileSum(root *os.Root, name string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return sum, errors.New("not a file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func snapshotResponse(id string, m snapshotMeta) *agentapi.UploadProjectResponse {
	return &agentapi.UploadProjectResponse{SnapshotId: id, Digest: m.Digest, FileCount: m.Files, SizeBytes: m.Bytes}
}

func invalidArchive(format string, args ...any) error {
	return agentapi.NewError(agentapi.ReasonInvalidArgument, "the archive is not accepted: "+fmt.Sprintf(format, args...))
}

// unpack writes a tar archive into the empty folder dest, through os.Root so
// that nothing is written outside it, not even by following a link of the
// archive. It accepts regular files, folders and relative symbolic links, and
// afterwards resolves every link: one that leaves the folder, is missing or
// loops refuses the whole archive. folder is what the archive names as the
// project's place in it, or empty: around that nothing but modules is accepted.
func unpack(archive io.Reader, dest string) (files uint32, size uint64, folder string, err error) {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return 0, 0, "", agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
	}
	defer root.Close()
	outside := func(name string) bool { return folder != "" && !strings.HasPrefix(name, folder+"/") }
	type entry struct {
		name string
		mode fs.FileMode
	}
	var folders []entry
	var links []string
	var entries int
	reader := tar.NewReader(archive)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, 0, "", invalidArchive("it cannot be read")
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			if named, ok := header.PAXRecords[agentapi.ArchiveFolder]; ok {
				if clean, ok := cleanName(named); !ok || clean != named || named == "." || folder != "" || entries > 0 {
					return 0, 0, "", invalidArchive("the project's folder in it is not valid")
				}
				folder = named
			}
			continue
		}
		if entries++; entries > maxArchiveFiles {
			return 0, 0, "", agentapi.NewError(agentapi.ReasonLimitExceeded, "the project has too many files")
		}
		name, ok := cleanName(header.Name)
		if !ok {
			return 0, 0, "", invalidArchive("a path leaves the project or is not valid")
		}
		if name == "." {
			if header.Typeflag != tar.TypeDir {
				return 0, 0, "", invalidArchive("a path leaves the project or is not valid")
			}
			continue
		}
		mode := fs.FileMode(header.Mode) & 0o777
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o700); err != nil {
				return 0, 0, "", invalidArchive("a folder cannot be made")
			}
			folders = append(folders, entry{name, mode})
		case tar.TypeReg:
			if outside(name) && path.Ext(name) != ".pkl" {
				return 0, 0, "", invalidArchive("a file outside the project is not a module")
			}
			if size += uint64(max(header.Size, 0)); size > maxUnpackedBytes {
				return 0, 0, "", agentapi.NewError(agentapi.ReasonLimitExceeded, "the project is too large")
			}
			if err := makeParent(root, name); err != nil {
				return 0, 0, "", err
			}
			file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return 0, 0, "", invalidArchive("a file cannot be made, or is there twice")
			}
			_, copyErr := io.Copy(file, io.LimitReader(reader, header.Size))
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil {
				return 0, 0, "", invalidArchive("a file is cut short")
			}
			if err := root.Chmod(name, mode); err != nil {
				return 0, 0, "", agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
			}
			files++
		case tar.TypeSymlink:
			if outside(name) {
				return 0, 0, "", invalidArchive("a link is outside the project")
			}
			if header.Linkname == "" || path.IsAbs(header.Linkname) || strings.ContainsRune(header.Linkname, 0) {
				return 0, 0, "", invalidArchive("a link is absolute or empty")
			}
			if err := makeParent(root, name); err != nil {
				return 0, 0, "", err
			}
			if err := root.Symlink(header.Linkname, name); err != nil {
				return 0, 0, "", invalidArchive("a link cannot be made, or is there twice")
			}
			links = append(links, name)
		default:
			return 0, 0, "", invalidArchive("it holds something that is not a file, folder or link")
		}
	}
	// Every link must lead to something inside the project. Root.Stat follows
	// links, and fails on one that leaves, is missing or loops.
	project := root
	if folder != "" {
		if project, err = root.OpenRoot(folder); err != nil {
			return 0, 0, "", invalidArchive("it does not hold the project's folder")
		}
		defer project.Close()
	}
	for _, link := range links {
		if _, err := project.Stat(strings.TrimPrefix(link, folder+"/")); err != nil {
			return 0, 0, "", invalidArchive("a link leaves the project, is missing or loops")
		}
	}
	// Modes of folders last, so that a read-only folder is still filled.
	sort.Slice(folders, func(i, j int) bool { return len(folders[i].name) > len(folders[j].name) })
	for _, folder := range folders {
		if err := root.Chmod(folder.name, folder.mode|0o700); err != nil {
			return 0, 0, "", agentapi.NewError(agentapi.ReasonInternal, "the agent cannot store snapshots")
		}
	}
	return files, size, folder, nil
}

// cleanName is an archive path made plain, or false if it is absolute, leaves
// the project or is not usable.
func cleanName(name string) (string, bool) {
	if name == "" || len(name) > maxNameBytes || strings.ContainsRune(name, 0) || path.IsAbs(name) {
		return "", false
	}
	clean := path.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

func makeParent(root *os.Root, name string) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return invalidArchive("a folder cannot be made")
		}
	}
	return nil
}

// errDamagedMeta is a snapshot's metadata that was read and is not whole.
var errDamagedMeta = errors.New("the snapshot's metadata is damaged")

func readMeta(dir string) (snapshotMeta, error) {
	var meta snapshotMeta
	data, err := os.ReadFile(dir + ".json")
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return meta, fmt.Errorf("%w: %v", errDamagedMeta, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return meta, err
	}
	if !info.IsDir() {
		return meta, fmt.Errorf("the snapshot is gone: %w", fs.ErrNotExist)
	}
	return meta, nil
}

// writeJSON replaces a file whole or not at all.
func writeJSON(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := name + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, durable.Sync(f), f.Close()); err == nil {
		err = os.Rename(tmp, name)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	dir, err := os.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	return errors.Join(durable.Sync(dir), dir.Close())
}

// errDamagedState is a stack's record of its snapshots that was read and is not
// whole.
var errDamagedState = errors.New("the record of the snapshots in use is damaged")

// loadState reads which snapshots of a stack are used. No record is an empty
// state; an error means it cannot be told.
func (d *Deploying) loadState(stack string) (stackState, error) {
	var state stackState
	data, err := os.ReadFile(filepath.Join(d.Snapshots, stack, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return stackState{}, fmt.Errorf("%w: %v", errDamagedState, err)
	}
	return state, nil
}

func (d *Deploying) saveState(stack string, state stackState) error {
	return writeJSON(filepath.Join(d.Snapshots, stack, "state.json"), state)
}

// beginSnapshotUse records, before anything runs, that a request uses a
// snapshot, so that a restart in the middle does not leave it unprotected. A
// damaged record stays as it is, since a new one would not say which snapshot
// the containers came from: nothing is removed until endSnapshotUse replaces it.
func (s *Service) beginSnapshotUse(d *Deploying, op *operation, id string) error {
	if op.snapshot == "" {
		return nil
	}
	s.deploying.snapshot.Lock()
	defer s.deploying.snapshot.Unlock()
	state, err := d.loadState(op.stack)
	if errors.Is(err, errDamagedState) {
		return nil
	}
	if state.Pending == nil {
		state.Pending = map[string]string{}
	}
	state.Pending[id] = op.snapshot
	if err == nil {
		err = d.saveState(op.stack, state)
	}
	if err != nil {
		return agentapi.NewError(agentapi.ReasonInternal, "the agent cannot record which snapshot is in use")
	}
	return nil
}

// endSnapshotUse says what a finished request did to the stack's snapshots. A
// request that changed nothing leaves the current one as it was.
func (s *Service) endSnapshotUse(d *Deploying, op *operation, id string, result host.Result) {
	if op.snapshot == "" || result.Outcome == host.OutcomeRunning {
		return
	}
	s.deploying.snapshot.Lock()
	defer s.deploying.snapshot.Unlock()
	if _, err := d.loadState(op.stack); errors.Is(err, errDamagedState) {
		// After an up of the whole stack that succeeded, no container uses the
		// files of another snapshot, which would be another configuration.
		if op.whole && result.Outcome == host.OutcomeSucceeded {
			_ = d.saveState(op.stack, stackState{Current: op.snapshot, Pending: s.othersPending(op)})
		}
		return
	}
	d.settleOne(op.stack, id, result)
}

// othersPending is what a stack's record says of the requests that run beside op.
func (s *Service) othersPending(op *operation) map[string]string {
	s.deploying.mu.Lock()
	defer s.deploying.mu.Unlock()
	pending := map[string]string{}
	for id, other := range s.deploying.running {
		if other != op && other.stack == op.stack && other.snapshot != "" {
			pending[id] = other.snapshot
		}
	}
	return pending
}

// settleOne ends a pending request and makes its snapshot the current one if it
// changed anything.
func (d *Deploying) settleOne(stack, id string, result host.Result) {
	state, _ := d.loadState(stack) // unreadable has no pending request
	snapshot, ok := state.Pending[id]
	if !ok {
		return
	}
	delete(state.Pending, id)
	if changedSomething(result) {
		state.Current = snapshot
	}
	_ = d.saveState(stack, state)
}

// changedSomething is whether a request may have changed the stack. A step
// whose result is unknown counts, since it may have.
func changedSomething(r host.Result) bool {
	// A save stops and starts containers and changes none, so whatever became of
	// it the files that are current stay so.
	if r.Action == host.Save {
		return false
	}
	if r.Outcome == host.OutcomeUnknown {
		return true
	}
	// An update that rolled back runs the containers it ran before, so the
	// files they were made from stay the current ones.
	for _, item := range r.Resources {
		if item.State == host.ResourceRestored {
			return false
		}
	}
	for _, item := range r.Resources {
		switch item.Verb {
		case host.VerbCreate, host.VerbRecreate, host.VerbStart, host.VerbStop, host.VerbRestart, host.VerbRemove, host.VerbRun, host.VerbRestore:
			if item.State == host.ResourceDone || item.State == host.ResourceFailed || item.State == host.ResourceUnknown {
				return true
			}
		}
	}
	return false
}

// settle looks at the requests recorded as pending that this process is not
// running, such as after a restart, and asks Dill how they ended.
func (s *Service) settle(ctx context.Context, d *Deploying, stack string) {
	state, _ := d.loadState(stack) // the callers refuse an unreadable one
	for id := range state.Pending {
		if s.operation(id) != nil {
			continue
		}
		result, err := d.Deployer.Status(ctx, id)
		var refusal *host.Error
		switch {
		case err == nil && result.Outcome != host.OutcomeRunning:
			d.settleOne(stack, id, result)
		case errors.As(err, &refusal) && refusal.Reason == host.ReasonNotFound:
			// Never recorded, so nothing ran.
			d.settleOne(stack, id, host.Result{})
		}
	}
}

var errSnapshotsUnread = agentapi.NewError(agentapi.ReasonInternal, "the agent cannot read its project copies")

func (s *Service) ListSnapshots(ctx context.Context, in *agentapi.ListSnapshotsRequest) (*agentapi.ListSnapshotsResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	stacks := []string{in.GetStack()}
	if in.GetStack() == "" {
		stacks = nil
		entries, err := os.ReadDir(d.Snapshots)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errSnapshotsUnread
		}
		for _, e := range entries {
			if e.IsDir() && validStack(e.Name()) {
				stacks = append(stacks, e.Name())
			}
		}
	} else if !validStack(in.GetStack()) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the stack name is not valid")
	}
	out := &agentapi.ListSnapshotsResponse{}
	s.deploying.snapshot.Lock()
	defer s.deploying.snapshot.Unlock()
	for _, stack := range stacks {
		s.settle(ctx, d, stack)
		state, err := d.loadState(stack)
		if err != nil {
			return nil, errSnapshotsUnread
		}
		entries, err := os.ReadDir(filepath.Join(d.Snapshots, stack))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errSnapshotsUnread
		}
		for _, e := range entries {
			if !e.IsDir() || !snapshotPattern.MatchString(e.Name()) {
				continue
			}
			meta, err := readMeta(filepath.Join(d.Snapshots, stack, e.Name()))
			if err != nil {
				continue
			}
			snapshot := &agentapi.Snapshot{
				SnapshotId: e.Name(), Stack: stack, Digest: meta.Digest, FileCount: meta.Files, SizeBytes: meta.Bytes,
				UploadedAt: timestamppb.New(meta.Uploaded), Current: state.Current == e.Name(),
			}
			for request, used := range state.Pending {
				if used == e.Name() {
					snapshot.InUseBy = append(snapshot.InUseBy, request)
				}
			}
			sort.Strings(snapshot.InUseBy)
			out.Snapshots = append(out.Snapshots, snapshot)
		}
	}
	return fit(out)
}

// RemoveSnapshot removes one snapshot, never the stack's current one or one a
// running request uses. Only Brine asks, for those no deploy record uses.
func (s *Service) RemoveSnapshot(ctx context.Context, in *agentapi.RemoveSnapshotRequest) (*agentapi.RemoveSnapshotResponse, error) {
	d, err := s.deployer()
	if err != nil {
		return nil, err
	}
	id := in.GetSnapshotId()
	if !snapshotPattern.MatchString(id) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the snapshot ID is not valid")
	}
	s.deploying.snapshot.Lock()
	defer s.deploying.snapshot.Unlock()
	entries, err := os.ReadDir(d.Snapshots)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, errSnapshotsUnread
	}
	for _, e := range entries {
		if !e.IsDir() || !validStack(e.Name()) {
			continue
		}
		dir := filepath.Join(d.Snapshots, e.Name(), id)
		if _, err := readMeta(dir); err != nil {
			continue
		}
		s.settle(ctx, d, e.Name())
		state, err := d.loadState(e.Name())
		if err != nil {
			return nil, errSnapshotsUnread
		}
		if state.Current == id {
			return nil, agentapi.NewError(agentapi.ReasonBusy, "the stack's last deploy used this snapshot")
		}
		for _, used := range state.Pending {
			if used == id {
				return nil, agentapi.NewError(agentapi.ReasonBusy, "a running request uses this snapshot")
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return nil, agentapi.NewError(agentapi.ReasonInternal, "the snapshot could not be removed")
		}
		_ = os.Remove(dir + ".json")
		return &agentapi.RemoveSnapshotResponse{}, nil
	}
	return nil, agentapi.NewError(agentapi.ReasonNotFound, "that snapshot does not exist")
}
