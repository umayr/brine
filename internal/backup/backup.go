// Package backup writes and restores snapshots of Brine's own state.
//
// A snapshot is consistent because nothing captured may change while it is
// copied: every file is read again afterwards and any difference discards the
// attempt. SQLite databases are never read as files; their owners write an
// online copy through their own connection inside that window.
package backup

import (
	"context"
	"crypto/rand"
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
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/umayr/brine/internal/durable"
	"github.com/umayr/brine/internal/store"
)

// Dir is one directory of Brine state. Role names its place in a snapshot.
type Dir struct {
	Role string `json:"role"`
	Path string `json:"path"`
}

// Key is a reference to externally provisioned secret material. Its bytes are
// never read or copied by a snapshot.
// Source describes what to capture.
type Source struct {
	Version string
	Dirs    []Dir
	// Databases maps a SQLite file below one of Dirs to its owner's online copy.
	Databases map[string]func(ctx context.Context, destination string) error
	// Lock holds Brine's own writer locks for the duration of the capture.
	Lock func(context.Context) (func(), error)
	// Inventory loads a restored copy with Brine's loaders.
	Inventory func(context.Context, Manifest, string) (Inventory, error)

	copied func(path string) error // test-only fault and race injection
}

// syncFile is replaced by tests, which see what is waited for.
var syncFile = durable.Sync

const (
	typeDir     = "dir"
	typeFile    = "file"
	typeSymlink = "symlink"

	manifestName = "manifest.json"
	filesName    = "files"
	attempts     = 3
)

// Entry is one captured filesystem object. Path is "<role>/<relative path>".
type Entry struct {
	Path   string      `json:"path"`
	Type   string      `json:"type"`
	Mode   fs.FileMode `json:"mode"`
	Size   int64       `json:"size,omitempty"`
	SHA256 string      `json:"sha256,omitempty"`
	Target string      `json:"target,omitempty"`

	modified int64 // source change detection only
}

// Manifest describes a complete snapshot.
type Manifest struct {
	Format    int       `json:"format"`
	Created   time.Time `json:"created"`
	Version   string    `json:"brine_version"`
	Sources   []Dir     `json:"sources"`
	Entries   []Entry   `json:"entries"`
	Inventory Inventory `json:"inventory"`
}

// Errors carry relative paths and fixed text only: never file contents.
var (
	ErrBusy    = errors.New("another snapshot is running")
	errChanged = errors.New("state changed while it was being captured")
)

var snapshotName = regexp.MustCompile(`^brine-\d{8}T\d{6}\.\d{9}Z$`)

func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))))
}

// resolve follows symlinks in the existing part of path.
func resolve(path string) (string, error) {
	tail := ""
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(resolved, tail), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
			return "", err
		}
		tail = filepath.Join(filepath.Base(path), tail)
		path = filepath.Dir(path)
	}
}

// openDestination returns the resolved private snapshot directory, locked.
func openDestination(path string, src Source) (string, *os.File, error) {
	resolved, err := resolve(path)
	if err != nil {
		return "", nil, errors.New("backup directory is unavailable")
	}
	for _, item := range src.Dirs {
		dir, err := resolve(item.Path)
		if err == nil && item.Role == "data" && resolved == filepath.Join(dir, ownFolder) {
			continue
		}
		if err != nil || within(resolved, dir) || within(dir, resolved) {
			return "", nil, fmt.Errorf("backup directory overlaps the %s directory", item.Role)
		}
	}
	if err := os.MkdirAll(resolved, 0700); err != nil {
		return "", nil, errors.New("backup directory is unavailable")
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", nil, errors.New("backup directory must be a private (0700) directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return "", nil, errors.New("backup directory must be owned by the Brine user")
	}
	lock, err := os.Open(resolved)
	if err != nil {
		return "", nil, errors.New("backup directory is unavailable")
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		lock.Close()
		return "", nil, ErrBusy
	}
	return resolved, lock, nil
}

// containerDataDir is where Brine's own agent keeps each stack's bind-mounted
// files and the data its containers write there.
const containerDataDir = "data/local-agent/stacks"

// projectCopies is where Brine's own agent keeps the projects sent to it: their
// files are stack files. An upload is unpacked in incomingCopies first.
const (
	projectCopies  = "data/local-agent/snapshots/"
	incomingCopies = projectCopies + ".incoming"
)

// What agents proposed is not Brine's state, and a restored Brine must have
// their server off, and stacks' data closed, which they are without their settings.
const (
	drafted       = "data/drafts"
	agentSettings = "data/agents.json"
	fileSettings  = "data/files.json"
)

// ownFolder is where snapshots go unless another folder is named. It is in the
// data folder, and no snapshot holds it.
const ownFolder = "backups"

// pklCopy is the Pkl Brine unpacks from itself, which it writes again from
// itself wherever it is missing.
const pklCopy = "data/pkl"

// temporary reports what a snapshot leaves out: drafts, those settings and
// Brine's own in-progress staging names, only where Brine creates them; a
// repository file with such a name is kept.
func temporary(name string) bool {
	if strings.HasPrefix(name, "data/") && store.IsSaveTemp(path.Base(name)) {
		return true
	}
	for _, pattern := range []string{"data/brine.lock", "data/" + ownFolder, "data/.switches-*", drafted, agentSettings, "data/.agents-*", fileSettings, "data/.files-*", pklCopy, incomingCopies, "data/stacks/.git-attempt-*", "data/.stack-new-*", "data/repositories/.new-*", "data/stacks/*/.meta-*", "data/.recipes-attempt-*", "data/.credentials-*", "data/.global-changes-*", "data/.git-credentials-*", "data/.git-settings-*", "data/.registry-logins-*", "data/.backup-destinations-*", "data/.webhooks-new", "data/config-variables/.variables-*", "data/managed-secrets/.bindings-*", "data/.catalogs-*", "data/catalogs/.new-*", "data/catalog-stacks/.tie-*",
		// The provider connections' non-secret part is captured and restored; the
		// credential file never is, so after a restore the connection is shown as
		// needing its credential again.
		"data/provider-credentials.json", "data/.provider-connections-*", "data/.provider-credentials-*"} {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

// scan walks every source directory. With a destination it also copies.
func scan(ctx context.Context, src Source, destination string) ([]Entry, error) {
	roots := make([]string, len(src.Dirs))
	for i, item := range src.Dirs {
		root, err := filepath.EvalSymlinks(item.Path)
		if err != nil {
			return nil, fmt.Errorf("the %s directory is unavailable", item.Role)
		}
		roots[i] = root
	}
	databases := map[string]bool{}
	for path := range src.Databases {
		resolved, err := resolve(path)
		if err != nil {
			return nil, errors.New("database path is unavailable")
		}
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			databases[resolved+suffix] = true
		}
	}
	var entries []Entry
	for i, item := range src.Dirs {
		err := filepath.WalkDir(roots[i], func(path string, d fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(roots[i], path)
			if err != nil {
				return errors.New("unexpected path")
			}
			name := filepath.ToSlash(filepath.Join(item.Role, rel))
			if walkErr != nil {
				if errors.Is(walkErr, fs.ErrNotExist) {
					return errChanged
				}
				return fmt.Errorf("cannot read %s", name)
			}
			// Another source directory nested here is captured under its own role.
			if path != roots[i] && d.IsDir() && slices.Contains(roots, path) {
				return fs.SkipDir
			}
			// What a container keeps in its bind mounts is the container's, not
			// Brine's: it is neither captured nor restored.
			if name == containerDataDir {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if temporary(name) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			// Never open a live database here: closing it would drop SQLite's locks.
			if databases[path] {
				return nil
			}
			// Repositories may carry database files; anywhere else they are state
			// without an online-copy owner.
			if ext := filepath.Ext(path); !d.IsDir() && (ext == ".db" || ext == ".sqlite") && !strings.HasPrefix(name, "data/stacks/") && !strings.HasPrefix(name, "data/repositories/") && !strings.HasPrefix(name, projectCopies) {
				return fmt.Errorf("%s is a database that cannot be captured safely while Brine runs", name)
			}
			info, err := d.Info()
			if err != nil {
				return errChanged
			}
			entry := Entry{Path: name, Mode: info.Mode().Perm(), modified: info.ModTime().UnixNano()}
			switch {
			case info.IsDir():
				entry.Type, entry.modified = typeDir, 0
				if destination != "" {
					if err := os.MkdirAll(filepath.Join(destination, filepath.FromSlash(name)), 0700); err != nil {
						return errors.New("cannot write the snapshot")
					}
				}
			case info.Mode()&fs.ModeSymlink != 0:
				entry.Type, entry.Mode = typeSymlink, 0
				if entry.Target, err = os.Readlink(path); err != nil {
					return errChanged
				}
			case info.Mode().IsRegular():
				entry.Type = typeFile
				target := ""
				if destination != "" {
					target = filepath.Join(destination, filepath.FromSlash(name))
				}
				if entry.Size, entry.SHA256, err = copyFile(path, target, true); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				if destination != "" && src.copied != nil {
					if err := src.copied(name); err != nil {
						return err
					}
				}
			default:
				return fmt.Errorf("%s is not a regular file, directory or symlink", name)
			}
			entries = append(entries, entry)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// copyFile hashes source and, with a destination, writes a private copy, which
// is on the disk when it returns if durably is set.
func copyFile(source, destination string, durably bool) (int64, string, error) {
	in, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, "", errChanged
	}
	if err != nil {
		return 0, "", errors.New("cannot read")
	}
	defer in.Close()
	hash := sha256.New()
	writer := io.Writer(hash)
	var out *os.File
	if destination != "" {
		out, err = os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return 0, "", errors.New("cannot write the snapshot")
		}
		defer out.Close()
		writer = io.MultiWriter(hash, out)
	}
	size, err := io.Copy(writer, in)
	if err != nil {
		return 0, "", errors.New("copy failed")
	}
	if out != nil {
		var synced error
		if durably {
			synced = syncFile(out)
		}
		if errors.Join(synced, out.Close()) != nil {
			return 0, "", errors.New("cannot write the snapshot")
		}
	}
	return size, hex.EncodeToString(hash.Sum(nil)), nil
}

// capture writes one consistent copy of the source into destination.
func capture(ctx context.Context, src Source, destination string) ([]Entry, error) {
	if err := os.Mkdir(destination, 0700); err != nil {
		return nil, errors.New("cannot write the snapshot")
	}
	entries, err := scan(ctx, src, destination)
	if err != nil {
		return nil, err
	}
	var databases []Entry
	for path, online := range src.Databases {
		name := ""
		resolved, err := resolve(path)
		if err != nil {
			return nil, errors.New("database path is unavailable")
		}
		// The deepest source directory owns the database.
		depth := 0
		for _, item := range src.Dirs {
			root, err := resolve(item.Path)
			if err == nil && within(resolved, root) && len(root) > depth {
				rel, _ := filepath.Rel(root, resolved)
				name, depth = filepath.ToSlash(filepath.Join(item.Role, rel)), len(root)
			}
		}
		if name == "" {
			return nil, errors.New("database is outside the captured directories")
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if err := online(ctx, target); err != nil || os.Chmod(target, 0600) != nil {
			return nil, fmt.Errorf("online copy of %s failed", name)
		}
		size, sum, err := copyFile(target, "", false)
		if err != nil {
			return nil, fmt.Errorf("online copy of %s failed", name)
		}
		databases = append(databases, Entry{Path: name, Type: typeFile, Mode: 0600, Size: size, SHA256: sum})
	}
	after, err := scan(ctx, src, "")
	if err != nil {
		return nil, err
	}
	if !slices.Equal(entries, after) {
		return nil, errChanged
	}
	entries = append(entries, databases...)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	return entries, nil
}

// take writes one verified snapshot below destination and returns its name. The
// caller holds the destination's lock.
func take(ctx context.Context, destination string, src Source) (string, error) {
	// The destination lock proves any earlier staging directory was abandoned.
	stale, err := filepath.Glob(filepath.Join(destination, ".partial-*"))
	if err != nil {
		return "", errors.New("cannot inspect the backup directory")
	}
	for _, path := range stale {
		if err := remove(path); err != nil {
			return "", errors.New("cannot remove an abandoned partial snapshot")
		}
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errors.New("random source unavailable")
	}
	staging := filepath.Join(destination, ".partial-"+hex.EncodeToString(random[:]))
	check := staging + "-check"
	defer func() { _ = remove(staging); _ = remove(check) }()

	// Writers are held only for the capture, not for the verification after it.
	unlock := func() {}
	if src.Lock != nil {
		held, err := src.Lock(ctx)
		if err != nil {
			return "", err
		}
		unlock = sync.OnceFunc(held)
		defer unlock()
	}
	manifest := Manifest{Format: 1, Created: time.Now().UTC(), Version: src.Version, Sources: src.Dirs}
	for attempt := 1; ; attempt++ {
		if err := remove(staging); err != nil {
			return "", errors.New("cannot write the snapshot")
		}
		if err := os.Mkdir(staging, 0700); err != nil {
			return "", errors.New("cannot write the snapshot")
		}
		manifest.Entries, err = capture(ctx, src, filepath.Join(staging, filesName))
		if err == nil {
			break
		}
		if !errors.Is(err, errChanged) || attempt == attempts {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
	unlock()
	// Verify by restoring the staged copy and loading it before it counts.
	// That copy is removed again, so it is not waited for.
	if err := materialize(staging, manifest, leftOut(manifest.Entries), check, false); err != nil {
		return "", err
	}
	if src.Inventory != nil {
		if manifest.Inventory, err = src.Inventory(ctx, manifest, check); err != nil {
			return "", err
		}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", errors.New("cannot encode the manifest")
	}
	if err := writeFile(filepath.Join(staging, manifestName), data); err != nil {
		return "", err
	}
	if err := syncTree(staging); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	name := "brine-" + manifest.Created.Format("20060102T150405.000000000Z")
	if err := os.Rename(staging, filepath.Join(destination, name)); err != nil {
		return "", errors.New("cannot publish the snapshot")
	}
	if err := syncDir(destination); err != nil {
		return "", err
	}
	return name, nil
}

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot write the snapshot")
	}
	_, err = f.Write(data)
	if errors.Join(err, syncFile(f), f.Close()) != nil {
		return errors.New("cannot write the snapshot")
	}
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return errors.New("cannot sync the snapshot")
	}
	if errors.Join(syncFile(d), d.Close()) != nil {
		return errors.New("cannot sync the snapshot")
	}
	return nil
}

func syncTree(root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("cannot sync the snapshot")
		}
		if d.IsDir() {
			return syncDir(path)
		}
		return nil
	})
}

// remove deletes a tree even when restored directory modes are read-only.
func remove(root string) error {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0700)
		}
		return nil
	})
	return os.RemoveAll(root)
}

// Verify checks that a snapshot holds exactly what its manifest lists.
func Verify(snapshot string) (Manifest, error) { return verify(snapshot, true) }

// verify without contents reads no file: it compares names, kinds and sizes.
func verify(snapshot string, contents bool) (Manifest, error) {
	var manifest Manifest
	data, err := os.ReadFile(filepath.Join(snapshot, manifestName))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Format != 1 || len(manifest.Entries) == 0 {
		return manifest, errors.New("snapshot manifest is missing or invalid")
	}
	kinds := map[string]string{}
	expected := map[string]Entry{}
	for _, e := range manifest.Entries {
		path := filepath.FromSlash(e.Path)
		if !filepath.IsLocal(path) || filepath.Clean(path) != path || kinds[e.Path] != "" {
			return manifest, errors.New("snapshot manifest has an unsafe path")
		}
		// Every parent must be a captured directory, so nothing writes through a link.
		if parent := filepath.ToSlash(filepath.Dir(path)); parent != "." && kinds[parent] != typeDir {
			return manifest, errors.New("snapshot manifest has an unsafe path")
		}
		kinds[e.Path] = e.Type
		if e.Type != typeSymlink {
			expected[e.Path] = e
		}
	}
	root := filepath.Join(snapshot, filesName)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errors.New("snapshot is unreadable")
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return errors.New("snapshot is unreadable")
		}
		name := filepath.ToSlash(rel)
		e, ok := expected[name]
		delete(expected, name)
		if !ok || (e.Type == typeDir) != d.IsDir() || (!d.IsDir() && !d.Type().IsRegular()) {
			return fmt.Errorf("snapshot has an unlisted or changed entry: %s", name)
		}
		if e.Type == typeFile {
			info, err := d.Info()
			ok := err == nil && info.Size() == e.Size
			if ok && contents {
				size, sum, err := copyFile(path, "", false)
				ok = err == nil && size == e.Size && sum == e.SHA256
			}
			if !ok {
				return fmt.Errorf("snapshot file does not match its manifest: %s", name)
			}
		}
		return nil
	})
	if err != nil {
		return manifest, err
	}
	if len(expected) != 0 {
		return manifest, errors.New("snapshot is missing listed files")
	}
	return manifest, nil
}

// Restore verifies a snapshot and recreates its directories below a new or
// empty target, one per role, with their recorded modes and links. It returns
// the names of the links it left out, as they lead outside or nowhere.
func Restore(snapshot, target string) (Manifest, []string, error) {
	manifest, err := Verify(snapshot)
	if err != nil {
		return manifest, nil, err
	}
	if entries, err := os.ReadDir(target); err == nil && len(entries) != 0 {
		return manifest, nil, errors.New("restore target must be new or empty")
	}
	out := leftOut(manifest.Entries)
	return manifest, out, materialize(snapshot, manifest, out, target, true)
}

// materialize writes what the manifest lists, but not the links named in out.
func materialize(snapshot string, manifest Manifest, out []string, target string, durably bool) error {
	if err := os.MkdirAll(target, 0700); err != nil {
		return errors.New("cannot create the restore target")
	}
	skip := map[string]bool{}
	for _, name := range out {
		skip[name] = true
	}
	var dirs []Entry
	for _, e := range manifest.Entries {
		path := filepath.Join(target, filepath.FromSlash(e.Path))
		var err error
		switch e.Type {
		case typeDir:
			err = os.Mkdir(path, 0700)
			dirs = append(dirs, e)
		case typeSymlink:
			if !skip[e.Path] {
				err = os.Symlink(e.Target, path)
			}
		case typeFile:
			var sum string
			_, sum, err = copyFile(filepath.Join(snapshot, filesName, filepath.FromSlash(e.Path)), path, durably)
			if err == nil && sum != e.SHA256 {
				err = errors.New("hash mismatch")
			}
			if err == nil {
				err = os.Chmod(path, e.Mode)
			}
		default:
			err = errors.New("unknown entry type")
		}
		if err != nil {
			return fmt.Errorf("cannot restore %s", e.Path)
		}
	}
	for _, e := range slices.Backward(dirs) {
		if err := os.Chmod(filepath.Join(target, filepath.FromSlash(e.Path)), e.Mode); err != nil {
			return fmt.Errorf("cannot restore %s", e.Path)
		}
	}
	return nil
}

// snapshots returns published snapshot names, newest first.
func snapshots(destination string) ([]string, error) {
	entries, err := os.ReadDir(destination)
	if err != nil {
		return nil, errors.New("cannot list the backup directory")
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && snapshotName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	return names, nil
}

// prune keeps the newest keep verified snapshots and removes older verified
// ones. A snapshot that fails verification is neither counted nor removed. read
// says when the files of each were last read; those read within recheck are not
// read again, only looked at.
func prune(destination string, keep int, read map[string]time.Time) (removed, unverified []string, err error) {
	if keep < 1 {
		return nil, nil, errors.New("retention must keep at least one snapshot")
	}
	names, err := snapshots(destination)
	if err != nil {
		return nil, nil, err
	}
	kept := 0
	for _, name := range names {
		path := filepath.Join(destination, name)
		contents := time.Since(read[name]) >= recheck
		if _, err := verify(path, contents); err != nil {
			delete(read, name)
			unverified = append(unverified, name)
			continue
		}
		if contents {
			read[name] = time.Now()
		}
		if kept < keep {
			kept++
			continue
		}
		if err := remove(path); err != nil {
			return removed, unverified, fmt.Errorf("cannot remove expired snapshot %s", name)
		}
		delete(read, name)
		removed = append(removed, name)
	}
	return removed, unverified, nil
}
