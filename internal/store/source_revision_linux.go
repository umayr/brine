//go:build linux

package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Keep descriptor-relative reads on the same mount, including bind mounts on
// the same device. No approximation on kernels/filesystems without openat2.
func openSourceAt(parent int, name string, directory bool) (*os.File, unix.Stat_t, error) {
	return openSourceKind(parent, name, directory, false)
}

// openSourceKind is openSourceAt; nested says the folder is below the stack's
// own: the stack's folder must be exactly 0700, a folder in it may also be an
// older 0755 one, but never one another user owns or can write to.
func openSourceKind(parent int, name string, directory, nested bool) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if directory {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat2(parent, name, &unix.OpenHow{Flags: uint64(flags), Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return nil, st, ErrSourceUnavailable
	}
	f := os.NewFile(uintptr(fd), name)
	for _, attr := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		if _, err := unix.Fgetxattr(fd, attr, nil); err != unix.ENODATA {
			f.Close()
			return nil, st, ErrSourceUnavailable
		}
	}
	typ, perm := uint32(unix.S_IFREG), uint32(0600)
	if directory {
		typ, perm = unix.S_IFDIR, 0700
	}
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != typ || !(st.Mode&07777 == perm || nested && st.Mode&022 == 0) || st.Uid != uint32(os.Geteuid()) || (!directory && st.Nlink != 1) {
		f.Close()
		return nil, st, ErrSourceUnavailable
	}
	return f, st, nil
}
func readSourceFile(dir int, name string, limit int) ([]byte, error) {
	f, before, e := openSourceAt(dir, name, false)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	if before.Size > int64(limit) {
		return nil, ErrSourceUnavailable
	}
	b, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	var after unix.Stat_t
	if e != nil || int64(len(b)) != before.Size || len(b) > limit || unix.Fstat(int(f.Fd()), &after) != nil || after.Ctim != before.Ctim {
		return nil, ErrSourceUnavailable
	}
	return b, nil
}
func sourceState(ctx context.Context, stacks int, name string) (SourceView, *Stack, error) {
	return sourceStateAt(ctx, stacks, name, name)
}
func sourceStateAt(ctx context.Context, stacks int, dir, name string) (SourceView, *Stack, error) {
	var v SourceView
	root, identity, e := openSourceAt(stacks, dir, true)
	if e != nil {
		return v, nil, e
	}
	defer root.Close()
	raw, e := readSourceFile(int(root.Fd()), "meta.json", 64<<10)
	if e != nil {
		return v, nil, e
	}
	var st Stack
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&st) != nil || d.Decode(new(any)) != io.EOF || st.Name != name || st.Git != nil || st.CreatedAt.IsZero() || st.UpdatedAt.IsZero() || !st.SourceHistory.valid() {
		return v, nil, ErrSourceUnavailable
	}
	// Source publication accepts only the registration format written by
	// Brine. Duplicate, aliased or omitted fields are ambiguous authority.
	canonical, err := json.Marshal(&st)
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, raw) != nil || !bytes.Equal(canonical, compact.Bytes()) {
		return v, nil, ErrSourceUnavailable
	}
	v.Files = make(map[string][]byte)
	size, entries, visited := 0, 0, 0
	// relaxed: the folder, or one above it, is not exactly 0700, which only a
	// plain file may rely on.
	var walk func(*os.File, string, bool) error
	walk = func(dir *os.File, prefix string, relaxed bool) error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			es, err := dir.ReadDir(1)
			if err == io.EOF {
				break
			}
			if err != nil {
				return ErrSourceUnavailable
			}
			item := es[0]
			// What a container keeps is looked past, but not without end.
			if visited++; visited > 100000 {
				return &folderError{strings.TrimSuffix(prefix, "/"), "holds too many entries to look through; move its data out of the stack's folder"}
			}
			p := prefix + item.Name()
			if p == "meta.json" {
				continue
			}
			// A save that was cut off left this. Every save holds the store's
			// lock, so none is writing it now.
			if item.Type().IsRegular() && IsSaveTemp(item.Name()) {
				if unix.Unlinkat(int(dir.Fd()), item.Name(), 0) != nil {
					return ErrSourceUnavailable
				}
				continue
			}
			// A plain file, other than Pkl, at any depth is source only when the
			// editor made it. One a container wrote is not read, kept or restored.
			plain := !item.IsDir() && plainFileName(item.Name()) && !(prefix == "" && strings.EqualFold(p, "meta.json"))
			if plain && item.Type().IsRegular() && !st.kept(p) {
				v.Ignored = append(v.Ignored, p)
				continue
			}
			if relaxed && !item.IsDir() && isPklName(item.Name()) {
				return &folderError{strings.TrimSuffix(prefix, "/"), "holds Pkl files; run chmod 700 on it"}
			}
			if entries++; entries > 256 {
				return ErrSourceUnavailable
			}
			if plain && !plainKeptPath(p) || !plain && !sourcePathOK(p, item.IsDir()) {
				return ErrSourceUnavailable
			}
			if item.IsDir() {
				sub, subst, err := openSourceKind(int(dir.Fd()), item.Name(), true, true)
				if err != nil {
					return folderUnavailable(int(dir.Fd()), item.Name(), p)
				}
				err = walk(sub, p+"/", relaxed || subst.Mode&07777 != 0700)
				sub.Close()
				if err != nil {
					return err
				}
				// A folder with nothing in it that counts is not part of the
				// source, and is harmless: it is not captured.
				continue
			}
			if len(v.Files) >= maxSourceFiles {
				return ErrSourceUnavailable
			}
			b, err := readSourceFile(int(dir.Fd()), item.Name(), maxSourceSize-size)
			if err != nil {
				return err
			}
			v.Files[p] = b
			size += len(b)
		}
		return nil
	}
	if e = walk(root, "", false); e != nil {
		return v, nil, e
	}
	// A file the stack keeps that is missing, or is a folder now, is a source that
	// cannot be read, as it is for a deploy.
	for _, kept := range st.SourceFiles {
		if _, ok := v.Files[kept]; !ok {
			return v, nil, ErrSourceUnavailable
		}
	}
	v.Entrypoint = st.EffectiveEntrypoint()
	if !validSourceFiles(v.Files, v.Entrypoint) {
		return v, nil, ErrSourceUnavailable
	}
	if st.SourceHistory != nil {
		v.Scope = revisionScope(&st, st.SourceHistory.Identity)
		v.Revisions = slices.Clone(st.SourceHistory.Revisions)
	}
	v.Baseline = sourceBaseline(&st, fmt.Sprintf("%d/%d", identity.Dev, identity.Ino), v.Files)
	return v, &st, nil
}
func (s *FSStore) ReviewSource(ctx context.Context, name string) (SourceView, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.sourceInterrupted(name); err != nil {
		return SourceView{}, err
	}
	fd, e := s.stacksFD()
	if e != nil {
		return SourceView{}, ErrSourceUnavailable
	}
	defer unix.Close(fd)
	v, _, e := sourceState(ctx, fd, name)
	return v, e
}

// Caller holds deployment admission for the review/commit. The store mutex
// excludes local editor/API writers; the root flock excludes another process
// from the admission check through workspace publication.
// External concurrent workspace writers are unsupported.
func (s *FSStore) CommitSource(ctx context.Context, name, baseline string, build SourceChange) error {
	return s.commitSource(ctx, name, baseline, false, build)
}
func (s *FSStore) CommitAutomaticCheckpoint(ctx context.Context, name, baseline string, build SourceChange) error {
	return s.commitSource(ctx, name, baseline, true, build)
}

func (s *FSStore) commitSource(ctx context.Context, name, baseline string, automatic bool, build SourceChange) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.lockRoot()
	if err != nil {
		return err
	}
	defer unix.Close(root)
	if err := s.sourceInterrupted(name); err != nil {
		return err
	}
	fd, e := s.stacksFD()
	if e != nil {
		return ErrSourceUnavailable
	}
	defer unix.Close(fd)
	v, st, e := sourceState(ctx, fd, name)
	if e != nil {
		return e
	}
	if v.Baseline != baseline {
		return ErrSourceStale
	}
	if automatic {
		var enabled bool
		if st.AutoCheckpoint != nil {
			enabled = *st.AutoCheckpoint
		} else {
			enabled, e = readSourceCheckpointDefault(root)
			if e != nil {
				return e
			}
		}
		if !enabled {
			return ErrSourceCheckpointDisabled
		}
	}
	lineage := st.SourceHistory
	if lineage == nil {
		lineage, e = newLineage()
		if e != nil {
			return e
		}
		v.Scope = revisionScope(st, lineage.Identity)
	}
	next, e := build(v)
	if e != nil {
		return e
	}
	if len(next.NewRevisions) > 2 || (len(next.NewRevisions) == 0 && (!next.SetAutoCheckpoint || next.Files != nil)) ||
		(next.SetAutoCheckpoint && next.Files != nil) || (automatic && (next.SetAutoCheckpoint || next.Files != nil || len(next.NewRevisions) != 1)) {
		return ErrSourceUnavailable
	}
	if len(next.NewRevisions) > 0 {
		lineage.Revisions = append(lineage.Revisions, next.NewRevisions...)
		st.SourceHistory = lineage
	}
	if next.SetAutoCheckpoint {
		st.AutoCheckpoint = next.AutoCheckpoint
	}
	if !st.SourceHistory.valid() || (st.AutoCheckpoint != nil && *st.AutoCheckpoint && st.SourceHistory == nil) {
		return ErrSourceUnavailable
	}
	// Nothing is published in the workspace until the exact object(s) are durable.
	verify := func() error {
		check, _, err := sourceState(ctx, fd, name)
		if err != nil {
			return err
		}
		if check.Baseline != baseline {
			return ErrSourceStale
		}
		return ctx.Err()
	}
	if e = verify(); e != nil {
		return e
	}
	if next.Files == nil {
		if e = s.writeMeta(st); e != nil {
			return ErrSourceUncertain
		}
		return nil
	}
	if !validSourceFiles(next.Files, next.Entrypoint) {
		return ErrSourceUnavailable
	}
	// What the restored folder holds is the source: the plain files it carries
	// are the ones the stack keeps, and none the live folder has that capture
	// ignored, since the swap would leave them behind.
	if len(v.Ignored) > 0 {
		return fmt.Errorf("%w: %s", ErrSourceUnavailable, IgnoredFilesMessage(v.Ignored))
	}
	st.SourceFiles = nil
	for p := range next.Files {
		if plainKeptPath(p) {
			st.keep(p)
		}
	}
	if next.By != "" {
		if st.ChangedBy == nil {
			st.ChangedBy = map[string]time.Time{}
		}
		st.ChangedBy[next.By] = time.Now().UTC()
	}
	// A revision may be an agent's that nobody planned, and none says so. Once
	// an agent wrote source here, what a restore brings back needs a plan too.
	if st.Agent != nil {
		before := map[string]string{}
		for p, b := range next.Files {
			if was, there := v.Files[p]; !there || !bytes.Equal(was, b) {
				before[p] = SourceMark(string(was), there)
			}
		}
		for p, was := range v.Files {
			if _, stays := next.Files[p]; !stays {
				before[p] = SourceMark(string(was), true)
			}
		}
		st.agentWrote(before)
	}
	st.Entrypoint = next.Entrypoint
	st.PklPath = filepath.Join(s.stackDir(name), next.Entrypoint)
	st.UpdatedAt = time.Now().UTC()
	commit, observeErr := s.prepareMetadata(st, "restore", name)
	if observeErr != nil {
		return observeErr
	}
	defer func() { commit.Done(resultErr) }()
	// Both directories are private siblings. A leftover stage is an explicit
	// durable fence (also checked when the optional archive is no longer open).
	stage := stageName(name)
	if e = unix.Mkdirat(fd, stage, 0700); e != nil {
		return ErrSourceInterrupted
	}
	if e = unix.Fsync(fd); e != nil {
		return ErrSourceInterrupted
	}
	stagePath := filepath.Join(s.dataDir, "stacks", stage)
	if e = stageSourceTree(stagePath, st, next.Files); e != nil {
		return ErrSourceInterrupted
	}
	staged, meta, err := sourceStateAt(ctx, fd, stage, name)
	if err != nil || sourceBaseline(st, "", next.Files) != sourceBaseline(meta, "", staged.Files) {
		return ErrSourceInterrupted
	}
	if e = verify(); e != nil {
		if removeReviewedTree(stagePath, next.Files) != nil || unix.Fsync(fd) != nil {
			return ErrSourceInterrupted
		}
		return e
	}
	if e = unix.Renameat2(fd, stage, fd, name, unix.RENAME_EXCHANGE); e != nil {
		return ErrSourceInterrupted
	}
	if e = unix.Fsync(fd); e != nil {
		return ErrSourceUncertain
	}
	// Only remove the reviewed, previously retained source tree, never an
	// unknown or mounted subtree. stage is not a valid Brine stack registration.
	old, _, e := sourceStateAt(context.Background(), fd, stage, name)
	if e != nil || old.Baseline != baseline {
		return ErrSourceUncertain
	}
	if e = removeReviewedTree(stagePath, v.Files); e != nil {
		return ErrSourceUncertain
	}
	if e = unix.Fsync(fd); e != nil {
		return ErrSourceUncertain
	}
	return nil
}
func stageSourceTree(dir string, st *Stack, files map[string][]byte) error {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	dirs := map[string]bool{".": true}
	put := func(p string, b []byte) error {
		f, e := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(b)
		return errors.Join(e, f.Sync(), f.Close())
	}
	for p, b := range files {
		d := filepath.Dir(p)
		if e = root.MkdirAll(d, 0700); e != nil {
			return e
		}
		for d != "." {
			dirs[d] = true
			d = filepath.Dir(d)
		}
		if e = put(p, b); e != nil {
			return e
		}
	}
	meta, e := json.MarshalIndent(st, "", "  ")
	if e != nil {
		return e
	}
	if e = put("meta.json", meta); e != nil {
		return e
	}
	for d := range dirs {
		f, e := root.Open(d)
		if e != nil {
			return e
		}
		if e = errors.Join(f.Sync(), f.Close()); e != nil {
			return e
		}
	}
	return nil
}

// Unlike recursive removal, unlink exactly the known files/dirs. Unexpected
// entries keep the fence in place. Never descend into an unreviewed directory.
func removeReviewedTree(dir string, files map[string][]byte) error {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return e
	}
	defer root.Close()
	dirs := map[string]bool{}
	for p := range files {
		if e = root.Remove(p); e != nil {
			return e
		}
		for d := filepath.Dir(p); d != "."; d = filepath.Dir(d) {
			dirs[d] = true
		}
	}
	if e = root.Remove("meta.json"); e != nil {
		return e
	}
	ordered := make([]string, 0, len(dirs))
	for d := range dirs {
		ordered = append(ordered, d)
	}
	slices.SortFunc(ordered, func(a, b string) int { return strings.Compare(b, a) })
	for _, d := range ordered {
		if e = root.Remove(d); e != nil {
			return e
		}
	}
	return os.Remove(dir)
}

func revisionScope(stack *Stack, id string) string {
	b, _ := json.Marshal([]string{"brine/workspace-source/v1", stack.Name, stack.CreatedAt.UTC().Format(time.RFC3339Nano), id})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func sourcePathOK(p string, dir bool) bool {
	if !path.IsAbs(p) && path.Clean(p) == p && len(p) <= 1024 {
		parts := strings.Split(p, "/")
		if len(parts) > 16 {
			return false
		}
		for _, s := range parts {
			if !sourceComponent.MatchString(s) {
				return false
			}
		}
		// Pkl is source at any depth; a plain file is source where the stack's own
		// record keeps it (plainKeptPath), which this does not say.
		return dir || isPklName(path.Base(p))
	}
	return false
}

// plainFileName is a name the editor may keep: one plain component that is not
// Pkl.
func plainFileName(name string) bool { return sourceComponent.MatchString(name) && !isPklName(name) }

// plainKeptPath is a path the editor may keep beside the Pkl files, at the top
// level or below it: plain components, no more than maxKeptDepth of them, not
// Pkl and not the stack's metadata. The stack's own record says whether it is
// kept.
func plainKeptPath(p string) bool {
	return !isPklName(path.Base(p)) && validateSourceFilename(p) == nil
}

func validSourceFiles(files map[string][]byte, entry string) bool {
	if len(files) == 0 || len(files) > maxSourceFiles || !sourcePathOK(entry, false) || strings.Contains(entry, "/") || !strings.HasSuffix(entry, ".pkl") {
		return false
	}
	if _, ok := files[entry]; !ok {
		return false
	}
	size := 0
	for p, b := range files {
		if !sourcePathOK(p, false) && !plainKeptPath(p) {
			return false
		}
		size += len(b)
		if size > maxSourceSize {
			return false
		}
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if _, ok := files[d]; ok {
				return false
			}
		}
	}
	return true
}

func sourceBaseline(st *Stack, identity string, files map[string][]byte) string {
	b, _ := json.Marshal([]any{"source-review/v1", st, identity, files})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func newLineage() (*SourceLineage, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, ErrSourceUnavailable
	}
	return &SourceLineage{Identity: hex.EncodeToString(b[:])}, nil
}

// folderError is a source folder that cannot be read as source, with what is
// wrong with it and what to do. It is ErrSourceUnavailable to every check.
type folderError struct{ path, why string }

func (e *folderError) Error() string {
	return ErrSourceUnavailable.Error() + ": the folder " + e.path + " " + e.why
}
func (e *folderError) Is(target error) bool { return target == ErrSourceUnavailable }

// folderUnavailable says why the folder name, found as path, is not usable.
func folderUnavailable(parent int, name, path string) error {
	var st unix.Stat_t
	if unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
		return ErrSourceUnavailable
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return &folderError{path, "is not a folder; remove or rename it"}
	case st.Uid != uint32(os.Geteuid()):
		return &folderError{path, "belongs to another user; give it to the user Brine runs as (chown) and run chmod 700 on it"}
	case st.Mode&022 != 0:
		return &folderError{path, "can be written by others; run chmod 700 on it"}
	}
	return ErrSourceUnavailable
}
