package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// FSStore manages the stacks: their metadata and their files, on disk.
// Layout: {dataDir}/stacks/{id}/compose.pkl  (default entrypoint)
//
//	{dataDir}/stacks/{id}/meta.json    (holds the name)
type FSStore struct {
	dataDir          string
	mu               sync.RWMutex
	metadataObserver MetadataObserver
	metadataSync     func(int) error // test-only directory sync fault injection
	newID            func(name string) StackID
	held             func(host, name string, except StackID) bool // see SetHeld
}

// SetHeld has a name count as taken on a host while held says so, as that of a
// stack being moved to or from it is. It is set before the store is used, and
// held is called under the store's lock, so it must not call back.
func (s *FSStore) SetHeld(held func(host, name string, except StackID) bool) { s.held = held }

// Claim runs take while the name is free on host, and holds stacks from being
// made or moved until it returns, so that take can publish a hold on it.
func (s *FSStore) Claim(host, name string, except StackID, take func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.nameFree(host, name, except); err != nil {
		return err
	}
	return take()
}

// NewFSStore creates an FSStore rooted at dataDir, creating the stacks
// subdirectory if it does not already exist.
func NewFSStore(dataDir string) (*FSStore, error) {
	if info, err := os.Lstat(dataDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("unsafe data directory")
	}
	if err := mkdirPrivate(dataDir); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	stacksDir := filepath.Join(dataDir, "stacks")
	if info, err := os.Lstat(stacksDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("unsafe stacks directory")
	}
	if err := mkdirPrivate(stacksDir); err != nil {
		return nil, fmt.Errorf("create stacks dir: %w", err)
	}
	return &FSStore{dataDir: dataDir, newID: func(string) StackID { return newStackID() }}, nil
}

// SetNewID has new stacks take the ID that f gives, for tests that know a
// stack by its name, as one made before stacks had IDs is.
func (s *FSStore) SetNewID(f func(name string) StackID) { s.newID = f }

func (s *FSStore) stackDir(id StackID) string {
	return filepath.Join(s.dataDir, "stacks", string(id))
}

// repoDir is where the git clone lives for a git-backed stack.
func (s *FSStore) repoDir(id StackID) string {
	return filepath.Join(s.stackDir(id), "repo")
}

// filesDir returns the directory that holds .pkl files for a stack.
// For local stacks this is stackDir; for git-backed stacks it is repo/{folder}.
func (s *FSStore) filesDir(id StackID, git *GitSource) string {
	if git == nil {
		return s.stackDir(id)
	}
	return filepath.Join(s.repoDir(id), git.Folder)
}

func (s *FSStore) metaPath(id StackID) string {
	return filepath.Join(s.stackDir(id), "meta.json")
}

// entrypointOrDefault returns ep if non-empty, otherwise "compose.pkl".
func entrypointOrDefault(ep string) string {
	if ep == "" {
		return "compose.pkl"
	}
	return ep
}

func (s *FSStore) readMeta(id StackID) (*Stack, error) {
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	fd, err := s.stackFD(id)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	data, err := readWorkspaceFile(fd, "meta.json")
	if err != nil {
		if os.IsNotExist(err) {
			// The registration directory exists. Missing metadata is unknown
			// protected state, not evidence that no registration exists.
			return nil, fmt.Errorf("stack metadata unavailable: %w", ErrStackUnreadable)
		}
		return nil, err
	}
	var stack Stack
	if err := json.Unmarshal(data, &stack); err != nil {
		return nil, fmt.Errorf("%w: parse meta: %w", ErrStackUnreadable, err)
	}
	stack.ID = id
	if err := ValidateStackName(stack.Name); err != nil {
		return nil, fmt.Errorf("%w: stack %q metadata: %w", ErrStackUnreadable, id, err)
	}
	if err := validateFilename(entrypointOrDefault(stack.Entrypoint)); err != nil {
		return nil, fmt.Errorf("%w: stack %q metadata: %w", ErrStackUnreadable, id, err)
	}
	if stack.Git != nil {
		if err := validateFolder(stack.Git.Folder); err != nil {
			return nil, fmt.Errorf("%w: stack %q metadata: %w", ErrStackUnreadable, id, err)
		}
	}
	// Recompute the entrypoint path from the current data directory so that a
	// moved data dir (or a containerised brine) does not keep stale absolute paths.
	stack.PklPath = filepath.Join(s.filesDir(id, stack.Git), entrypointOrDefault(stack.Entrypoint))
	return &stack, nil
}

func (s *FSStore) writeMeta(stack *Stack) (resultErr error) {
	commit, e := s.prepareMetadata(stack, "write", stack.ID)
	if e != nil {
		return e
	}
	defer func() { commit.Done(resultErr) }()
	return s.writeMetaRaw(stack)
}

// metaWriteFault lets a test fail the write of a stack's metadata.
var metaWriteFault func(*Stack) error

func (s *FSStore) writeMetaRaw(stack *Stack) error {
	if metaWriteFault != nil {
		if err := metaWriteFault(stack); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(stack, "", "  ")
	if err != nil {
		return err
	}
	fd, err := s.stackFD(stack.ID)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err = writeWorkspaceMetadata(fd, data); err != nil {
		return err
	}
	return s.syncInventory()
}

func (s *FSStore) List() ([]*Stack, error) {
	stacks, _, err := s.ListReadable()
	return stacks, err
}

// Find is the one place that turns what a person or an address says, a stack's
// host ("" for this machine) and name, into the stack. Everything else is by ID.
func (s *FSStore) Find(host, name string) (*Stack, error) {
	return s.Finder()(host, name)
}

// Finder is Find for the many stacks of one list or form: the folders, which
// are all read for each Find, are read once, when first asked. It answers from
// that reading, so it is not to be kept, and not for use by several at once.
func (s *FSStore) Finder() func(host, name string) (*Stack, error) {
	var folders []stackFolder
	var read bool
	return func(host, name string) (*Stack, error) {
		// No stack has a name that is none, such as a network's "proxy.internal".
		// A folder whose name is lost goes by its ID, so that it can be deleted.
		if ValidateStackID(StackID(name)) != nil {
			return nil, notFoundStack(name)
		}
		if !read {
			s.mu.RLock()
			defer s.mu.RUnlock()
			var err error
			if folders, err = s.scan(); err != nil {
				return nil, err
			}
			read = true
		}
		return oneNamed(folders, host, name)
	}
}

func notFoundStack(name string) error { return fmt.Errorf("stack %q %w", name, ErrStackNotFound) }

func oneNamed(folders []stackFolder, host, name string) (*Stack, error) {
	// One that says it is on this host goes before one that may be on any.
	var unsure error
	for _, one := range folders {
		switch {
		case one.label() != name || !one.on(host):
		case one.anyHost:
			unsure = one.err
		default:
			return one.stack, one.err
		}
	}
	return nil, cmp.Or(unsure, notFoundStack(name))
}

// FolderOf is the ID of the stack Unreadable or List calls name on host, also of
// one that cannot be read, or empty where that is not one folder. As in Find, one
// that says it is on this host goes before one that may be on any.
func (s *FSStore) FolderOf(host, name string) (id StackID) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	folders, err := s.scan()
	if err != nil {
		return ""
	}
	var says, may []StackID
	for _, one := range folders {
		switch {
		case one.label() != name || !one.on(host):
		case one.anyHost:
			may = append(may, one.id)
		default:
			says = append(says, one.id)
		}
	}
	if len(says) == 0 {
		says = may
	}
	if len(says) != 1 {
		return ""
	}
	return says[0]
}

// Label is what to call the stack in a log or a list: its name, or its ID where
// that cannot be read, as of a stack that is gone.
func (s *FSStore) Label(id StackID) string {
	if stack, err := s.Get(id); err == nil {
		return stack.Name
	}
	return string(id)
}

func (s *FSStore) Get(id StackID) (*Stack, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	stack, err := s.readMeta(id)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("stack %w", ErrStackNotFound)
		}
		return nil, err
	}
	return stack, nil
}

// Create registers a stack of this machine with its compose.pkl. Like CreateFiles, it is never
// seen half made.
func (s *FSStore) Create(name, pklContent string) (*Stack, error) {
	return s.CreateFiles("", name, "compose.pkl", map[string]string{"compose.pkl": pklContent})
}

func (s *FSStore) Update(id StackID, pklContent string) (result *Stack, resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return nil, fmt.Errorf("read stack metadata: %w", err)
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return nil, fmt.Errorf("stack %q is read-only (git-backed): %w", stack.Name, ErrReadOnly)
	}
	ep := entrypointOrDefault(stack.Entrypoint)
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	stack.UpdatedAt = time.Now()
	commit, e := s.prepareMetadata(stack, "write", id)
	if e != nil {
		return nil, e
	}
	defer func() { commit.Done(resultErr) }()
	if err := writeWorkspaceFile(fd, ep, []byte(pklContent)); err != nil {
		return nil, fmt.Errorf("write pkl: %w", err)
	}
	if err := s.writeMetaRaw(stack); err != nil {
		return nil, fmt.Errorf("write meta: %w", err)
	}
	return stack, nil
}

func (s *FSStore) Delete(id StackID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	if _, err := s.readMeta(id); err != nil {
		return errors.New("stack not found")
	}
	commit, e := s.prepareMetadata(nil, "delete", id)
	if e != nil {
		return e
	}
	err := os.RemoveAll(s.stackDir(id))
	if err == nil {
		err = s.syncInventory()
	}
	commit.Done(err)
	return err
}

func (s *FSStore) ReadPkl(id StackID) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return "", err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return "", errors.New("stack not found")
	}
	ep := entrypointOrDefault(stack.Entrypoint)
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return "", fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	data, err := readWorkspaceFile(fd, ep)
	if err != nil {
		return "", fmt.Errorf("read pkl: %w", err)
	}
	return string(data), nil
}

// Files returns the addressable root .pkl filenames within the stack's files directory.
func (s *FSStore) Files(id StackID) ([]string, error) { return s.files(id, false, false, nil, nil) }

// SourceFiles is Files for sending the stack's files to be deployed. A file it
// cannot open, such as a link or one nobody can read, is an error that names
// the file and nothing else, where Files leaves it out of the list: a deploy
// that quietly lacks a file can come out different, not only fail.
func (s *FSStore) SourceFiles(id StackID) ([]string, error) {
	files, _, err := s.SourceReport(id)
	return files, err
}

// SourceReport is SourceFiles with what the search left out: a folder of the
// stack with more entries than can be searched, in which no module was found, is
// taken for data and named in a note, which the review shows.
func (s *FSStore) SourceReport(id StackID) (files, notes []string, err error) {
	files, err = s.files(id, true, false, &notes, nil)
	return files, notes, err
}

// GitSourceFiles is SourceFiles for a Git stack's own files, the ones Brine's
// editor wrote beside the tracked ones. A link is listed without being opened,
// since the archive decides whether it stays inside the folder; a file that is
// not a link and cannot be opened is an error naming it.
func (s *FSStore) GitSourceFiles(id StackID) ([]string, error) {
	return s.files(id, true, true, nil, nil)
}

// missing, where it is not nil, takes the names of recorded files that are not
// there, which are otherwise an error for a strict list.
func (s *FSStore) files(id StackID, strict, keepLinks bool, notes, missing *[]string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return nil, errors.New("stack not found")
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	dir := os.NewFile(uintptr(fd), "workspace")
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read stack dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		// Of a Git stack's folder, only Pkl files and the files its editor made are
		// found here: what Git tracks is listed by Git, and the rest is not the
		// stack's.
		ours := isPklName(e.Name()) || stack.kept(e.Name())
		if stack.Git != nil {
			ours = validateFilename(e.Name()) == nil || stack.kept(e.Name())
		}
		if !e.IsDir() && validateFilenameFor(stack, e.Name()) == nil && ours {
			if keepLinks && e.Type()&os.ModeSymlink != 0 {
				files = append(files, e.Name())
				continue
			}
			f, err := openWorkspaceFile(fd, e.Name(), unix.O_RDONLY)
			if err != nil {
				if strict {
					return nil, fmt.Errorf("%s cannot be read", e.Name())
				}
				continue
			}
			f.Close()
			files = append(files, e.Name())
		}
	}
	// Files the stack keeps below the top level are listed by the path it keeps
	// them under. One that cannot be opened is an error when the list is for a
	// deploy, and is left out of the editor's own list.
	for _, kept := range stack.SourceFiles {
		if !strings.Contains(kept, "/") {
			continue
		}
		f, err := openKeptFile(fd, kept, unix.O_RDONLY)
		if err != nil {
			if missing != nil && errors.Is(err, unix.ENOENT) {
				*missing = append(*missing, kept)
				continue
			}
			// A Git stack's may be gone with what was pulled.
			if strict && !(stack.Git != nil && errors.Is(err, unix.ENOENT)) {
				if errors.Is(err, unix.ENOENT) {
					return nil, fmt.Errorf("%s is recorded as a file of this stack but is missing", kept)
				}
				return nil, fmt.Errorf("%s is recorded as a file of this stack but cannot be read", kept)
			}
			continue
		}
		f.Close()
		files = append(files, kept)
	}
	// A file the stack keeps that is gone, or that something replaced with a
	// folder (an engine makes a missing bind source one), is not left out of what
	// is sent: every deploy would go without it. The editor's own list leaves it
	// out, and the file can be written again.
	if strict && stack.Git == nil {
		// Modules below the top level are source too, as capture counts them: an
		// import of lib/x.pkl needs it on the host. Each folder is searched on its
		// own, so data a container made in one does not stop the others.
		for _, e := range entries {
			if !e.IsDir() || e.Name() == ".git" {
				continue
			}
			w := &nestedWalk{}
			nested, err := nestedSource(fd, e.Name(), 1, sourceComponent.MatchString(e.Name()), w)
			switch {
			case errors.Is(err, errNestedBound) && w.modules > 0:
				return nil, fmt.Errorf("%w: %s/ holds more than %d entries and a Pkl module was found in it; move its data out", ErrTooManyEntries, e.Name(), maxNestedEntries)
			case errors.Is(err, errNestedBound):
				*notes = append(*notes, fmt.Sprintf("%s/ was not searched for modules: more than %d entries", e.Name(), maxNestedEntries))
			case err != nil:
				return nil, err
			default:
				files = append(files, nested...)
			}
		}
		for _, kept := range stack.SourceFiles {
			if strings.Contains(kept, "/") {
				continue // checked above
			}
			var found os.DirEntry
			for _, e := range entries {
				if e.Name() == kept {
					found = e
				}
			}
			switch {
			case found == nil && missing != nil:
				*missing = append(*missing, kept)
			case found == nil:
				return nil, fmt.Errorf("%s is recorded as a file of this stack but is missing", kept)
			case found.IsDir():
				return nil, fmt.Errorf("%s is recorded as a file of this stack but is a folder", kept)
			}
		}
	}
	return files, nil
}

// ReadSourceFile is ReadFile for sending the stack's files to be deployed: it
// also reads a module below the top level, by the path SourceFiles names it.
func (s *FSStore) ReadSourceFile(id StackID, filename string) (string, error) {
	if !strings.Contains(filename, "/") {
		return s.ReadFile(id, filename)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return "", err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return "", errors.New("stack not found")
	}
	if stack.Git != nil {
		return "", fmt.Errorf("invalid module path")
	}
	fd, err := s.workspaceFD(id, nil)
	if err != nil {
		return "", fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	var data []byte
	if isPklName(path.Base(filename)) {
		data, err = readNestedSource(fd, filename)
	} else if !stack.kept(filename) {
		return "", errNotKept(filename)
	} else {
		data, err = readKeptFile(fd, filename)
	}
	if err != nil {
		return "", fmt.Errorf("read file %q: %w", filename, err)
	}
	return string(data), nil
}

// ReadFile returns the content of a specific file within a stack. A binary file
// comes back as the bytes it holds: ReadFileBytes says so more plainly.
func (s *FSStore) ReadFile(id StackID, filename string) (string, error) {
	data, err := s.ReadFileBytes(id, filename)
	return string(data), err
}

// ReadFileBytes returns the content of a file within a stack, byte for byte.
func (s *FSStore) ReadFileBytes(id StackID, filename string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return nil, errors.New("stack not found")
	}
	if err := validateFilenameFor(stack, filename); err != nil {
		return nil, err
	}
	if stack.Git == nil && !isPklName(filename) && !stack.kept(filename) {
		return nil, errNotKept(filename)
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	var data []byte
	if strings.Contains(filename, "/") {
		data, err = readKeptFile(fd, filename)
	} else {
		data, err = readWorkspaceFile(fd, filename)
	}
	if err != nil {
		return nil, fmt.Errorf("read file %q: %w", filename, err)
	}
	return data, nil
}

// ReadGitFile returns the bytes of a file of a Git stack's folder, at any depth:
// a tracked file the stack deploys, such as a certificate beside the recipe. It
// opens without following links and says nothing of whether Git tracks the file,
// which the caller has already checked.
func (s *FSStore) ReadGitFile(id StackID, filename string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(id)
	if err != nil || stack.Git == nil {
		return nil, errors.New("stack not found")
	}
	if err := validateSourceFilename(filename); err != nil && validateFilename(filename) != nil {
		return nil, err
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	if strings.Contains(filename, "/") {
		return readKeptFile(fd, filename)
	}
	return readWorkspaceFile(fd, filename)
}

// WriteFile creates or overwrites a .pkl file within a stack, or a text file a
// workspace stack binds.
func (s *FSStore) WriteFile(id StackID, filename, content string) error {
	return s.writeFile(id, filename, []byte(content), false, false)
}

// WriteTrackedFile is WriteFile for a file the caller knows Git tracks in a Git
// stack's folder. WriteFile writes no other plain file there that exists and
// that the editor did not make.
func (s *FSStore) WriteTrackedFile(id StackID, filename, content string) error {
	return s.writeFile(id, filename, []byte(content), false, true)
}

// WriteFileBytes is WriteFile for a plain file of a workspace stack that may
// hold any bytes, such as a certificate or a keystore. Pkl is always text.
func (s *FSStore) WriteFileBytes(id StackID, filename string, data []byte) error {
	return s.writeFile(id, filename, data, true, false)
}

// IsBinary reports whether data is not text: not valid UTF-8, or holding a NUL.
func IsBinary(data []byte) bool { return !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 }

func (s *FSStore) writeFile(id StackID, filename string, content []byte, binary, tracked bool) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if err := validateFilenameFor(stack, filename); err != nil {
		return err
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", stack.Name)
	}
	if binary && stack.Git != nil {
		return fmt.Errorf("a Git stack's files come from Git")
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	plain := stack.Git == nil && !isPklName(filename)
	if stack.Git == nil {
		// A name that exists as something Brine does not keep, a file a container
		// wrote or a folder, is never written over, and one that differs only in
		// case is the same file on a case-insensitive file system.
		if binary && !plain {
			return errBinaryPkl(filename)
		}
		if plain && !binary && IsBinary(content) {
			return fmt.Errorf("%s is not text; upload it as a file instead", filename)
		}
		if err := checkSourceWrite(fd, stack, filename, len(content), plain); err != nil {
			return err
		}
	}
	// A new plain name is recorded before the file is made: a record without a
	// file is harmless and can be written again, where a file without a record
	// is one Brine would leave alone, and could neither list, write nor delete.
	recordFirst := plain && !stack.kept(filename)
	if plain {
		stack.keep(filename)
	}
	// A Git stack records the files the editor made, the only untracked ones
	// Commit and push takes.
	if stack.Git != nil {
		current, err := readGitFile(fd, filename)
		switch {
		case errors.Is(err, unix.ENOENT):
			recordFirst = !stack.kept(filename)
			stack.keep(filename)
		case validateFilename(filename) == nil: // a top-level Pkl file
		case err != nil:
			return fmt.Errorf("%s cannot be written", filename)
		case !tracked && !stack.kept(filename):
			return fmt.Errorf("%s already exists in this stack's folder and is not one of its files; Brine leaves it alone", filename)
		case IsBinary(current) || IsBinary(content):
			return fmt.Errorf("%s is not text", filename)
		}
	}
	stack.UpdatedAt = time.Now()
	commit, e := s.prepareMetadata(stack, "write", id)
	if e != nil {
		return e
	}
	defer func() { commit.Done(resultErr) }()
	if recordFirst {
		if err := s.writeMetaRaw(stack); err != nil {
			return err
		}
	}
	write := writeWorkspaceFile
	if strings.Contains(filename, "/") {
		write = writeKeptFile
	}
	if err := write(fd, filename, content); err != nil {
		if recordFirst {
			// The name is forgotten again, as far as it can be: a record without a
			// file is harmless, but there is no reason to keep one.
			stack.drop(filename)
			_ = s.writeMetaRaw(stack)
		}
		return fmt.Errorf("write file %q: %w", filename, err)
	}
	if recordFirst {
		return nil
	}
	return s.writeMetaRaw(stack)
}

// DeleteFile removes a .pkl file from a stack. Returns an error if it is the entrypoint or read-only.
func (s *FSStore) DeleteFile(id StackID, filename string) error {
	return s.deleteFile(id, filename, false)
}

// DeleteTrackedFile is DeleteFile for a file the caller knows Git tracks in a
// Git stack's folder.
func (s *FSStore) DeleteTrackedFile(id StackID, filename string) error {
	return s.deleteFile(id, filename, true)
}

// mayDelete is why filename may not be deleted from the stack, whether the
// editor is asked to or a push leaves it out.
func mayDelete(stack *Stack, filename string) error {
	if err := validateFilenameFor(stack, filename); err != nil {
		return err
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", stack.Name)
	}
	if entrypointOrDefault(stack.Entrypoint) == filename {
		return fmt.Errorf("cannot delete the entrypoint file %q", filename)
	}
	return nil
}

func (s *FSStore) deleteFile(id StackID, filename string, tracked bool) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if err := mayDelete(stack, filename); err != nil {
		return err
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	if stack.Git == nil && !isPklName(filename) && !stack.kept(filename) {
		return errNotKept(filename)
	}
	if stack.Git != nil && !tracked && validateFilename(filename) != nil && !stack.kept(filename) {
		return errNotKept(filename)
	}
	// A kept file that is already gone can still be forgotten.
	gone := false
	nested := strings.Contains(filename, "/")
	var f *os.File
	if nested {
		f, err = openKeptFile(fd, filename, unix.O_RDONLY)
	} else {
		f, err = openWorkspaceFile(fd, filename, unix.O_RDONLY)
	}
	switch {
	case err == nil:
		f.Close()
	case stack.Git == nil && !isPklName(filename) && errors.Is(err, unix.ENOENT):
		gone = true
	default:
		return err
	}
	if stack.Git != nil || !isPklName(filename) {
		stack.drop(filename)
	}
	stack.UpdatedAt = time.Now()
	commit, e := s.prepareMetadata(stack, "write", id)
	if e != nil {
		return e
	}
	defer func() { commit.Done(resultErr) }()
	if !gone && nested {
		if err := removeKeptFile(fd, filename); err != nil {
			return err
		}
	} else if !gone {
		if err := unix.Unlinkat(fd, filename, 0); err != nil {
			return err
		}
	}
	return s.writeMetaRaw(stack)
}

// SetEntrypoint changes the entrypoint file for a stack.
func (s *FSStore) SetEntrypoint(id StackID, filename string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	if err := validateFilename(filename); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", stack.Name)
	}
	dir := s.filesDir(id, stack.Git)
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	f, err := openWorkspaceFile(fd, filename, unix.O_RDONLY)
	if err != nil {
		return fmt.Errorf("file %q does not exist in stack", filename)
	}
	f.Close()
	stack.Entrypoint = filename
	stack.PklPath = filepath.Join(dir, filename)
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// ValidHostID reports whether id can name a paired host in stack metadata.
func ValidHostID(id string) bool { return hostIDPattern.MatchString(id) }

var hostIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// SetHost sets the paired host a stack deploys to, or "" for this machine. A
// host that has a stack of its name is refused with an ExistsError.
func (s *FSStore) SetHost(id StackID, host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	if host != "" && !ValidHostID(host) {
		return fmt.Errorf("invalid host id")
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.Host == host {
		return nil
	}
	if err := s.nameFree(host, stack.Name, id); err != nil {
		return err
	}
	stack.Host = host
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// SetAutoRollback sets Stack.AutoRollback.
func (s *FSStore) SetAutoRollback(id StackID, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.AutoRollback == on {
		return nil
	}
	stack.AutoRollback = on
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// SetBackupJob sets Stack.BackupJob.
func (s *FSStore) SetBackupJob(id StackID, job string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.BackupJob == job {
		return nil
	}
	stack.BackupJob = job
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// SetBroughtFrom sets Stack.BroughtFrom.
func (s *FSStore) SetBroughtFrom(id StackID, from ComposeApp) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	stack.BroughtFrom = &from
	return s.writeMeta(stack)
}

// CreateFromGit registers a new git-backed stack. The repo must already be
// cloned at RepoDir(id) by the caller.
func (s *FSStore) CreateFromGit(id StackID, host, name string, src *GitSource, entrypoint string) (*Stack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return nil, err
	}
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, fmt.Errorf("git source is required")
	}
	if err := validateFolder(src.Folder); err != nil {
		return nil, err
	}
	if entrypoint == "" {
		entrypoint = "compose.pkl"
	}
	if err := validateFilename(entrypoint); err != nil {
		return nil, err
	}
	// Check meta.json rather than the directory — the repo clone may have
	// already created the parent stack dir via MkdirAll.
	if _, err := os.Stat(s.metaPath(id)); err == nil {
		return nil, &ExistsError{name}
	}
	if err := s.nameFree(host, name, id); err != nil {
		return nil, err
	}
	stackFD, err := s.stackFD(id)
	if err != nil {
		return nil, fmt.Errorf("unsafe stack directory")
	}
	unix.Close(stackFD)
	filesDir := s.filesDir(id, src)
	pklPath := filepath.Join(filesDir, entrypoint)
	// Verify the entrypoint exists in the cloned repo.
	fd, err := s.workspaceFD(id, src)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	f, err := openWorkspaceFile(fd, entrypoint, unix.O_RDONLY)
	unix.Close(fd)
	if err != nil {
		return nil, fmt.Errorf("unsafe entrypoint")
	}
	f.Close()
	now := time.Now()
	stack := &Stack{
		ID:         id,
		Name:       name,
		Host:       host,
		CreatedAt:  now,
		UpdatedAt:  now,
		PklPath:    pklPath,
		Entrypoint: entrypoint,
		Git:        src,

		AutoRollback: true,
	}
	if err := s.writeMeta(stack); err != nil {
		_ = os.RemoveAll(s.stackDir(id))
		return nil, fmt.Errorf("write meta: %w", err)
	}
	return stack, nil
}

// UpdateGitStatus records the result of the most recent git pull.
func (s *FSStore) UpdateGitStatus(id StackID, commit, syncErr string, syncTime time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.Git == nil {
		return fmt.Errorf("stack %q is not git-backed", stack.Name)
	}
	stack.Git.LastSyncAt = &syncTime
	if syncErr == "" {
		stack.Git.LastCommit = commit
	}
	stack.Git.SyncError = syncErr
	return s.writeMeta(stack)
}

// UpdateGitSource updates the mutable configuration fields of a git-backed stack.
func (s *FSStore) UpdateGitSource(id StackID, src *GitSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("git source is required")
	}
	if err := validateFolder(src.Folder); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if stack.Git == nil {
		return fmt.Errorf("stack %q is not git-backed", stack.Name)
	}
	// A stack added from a repository follows that repository's settings.
	if was := stack.Git; was.Repository != "" && (src.Repository != was.Repository || src.URL != was.URL || src.Branch != was.Branch || src.Folder != was.Folder || src.ReadOnly != was.ReadOnly || src.Submodules != was.Submodules) {
		return ErrRepositorySource
	}
	fd, err := s.workspaceFD(id, src)
	if err != nil {
		return fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	// Preserve status fields; only update config fields.
	src.LastSyncAt = stack.Git.LastSyncAt
	src.LastCommit = stack.Git.LastCommit
	src.SyncError = stack.Git.SyncError
	src.AutoDeployOn = stack.Git.AutoDeployOn
	now := time.Now()
	if src.AutoDeploy && !stack.Git.AutoDeploy {
		src.AutoDeployOn = &now
	}
	stack.Git = src
	stack.UpdatedAt = now
	return s.writeMeta(stack)
}

// RepoDir returns the absolute path of the git clone directory for a stack.
// This path is valid even before the stack is registered (e.g. during git clone).
func (s *FSStore) RepoDir(id StackID) (string, error) {
	if err := ValidateStackID(id); err != nil {
		return "", err
	}
	fd, err := s.stackFD(id)
	if os.IsNotExist(err) {
		return s.repoDir(id), nil
	}
	if err != nil {
		return "", fmt.Errorf("unsafe stack directory")
	}
	defer unix.Close(fd)
	repo, err := unix.Openat(fd, "repo", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("unsafe repository directory")
	}
	if err == nil {
		unix.Close(repo)
	}
	return s.repoDir(id), nil
}

// SetApproval sets Stack.Approval. Setting what is already set keeps who set it.
func (s *FSStore) SetApproval(id StackID, required bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return errors.New("stack not found")
	}
	if (stack.Approval != nil && stack.Approval.Required) == required {
		return nil
	}
	now := time.Now().UTC()
	stack.Approval = &Approval{Required: required, By: by, At: now}
	stack.UpdatedAt = now
	return s.writeMeta(stack)
}

// SwitchToGit makes a workspace stack take its source from src, whose checkout
// is already at RepoDir(name). Nothing of the workspace's files is touched: they
// stay in the stack's folder, unused.
func (s *FSStore) SwitchToGit(id StackID, src *GitSource, entrypoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackID(id); err != nil {
		return err
	}
	if err := validateFolder(src.Folder); err != nil {
		return err
	}
	if err := validateFilename(entrypoint); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return err
	}
	if stack.Git != nil {
		return fmt.Errorf("stack %q already takes its source from Git", stack.Name)
	}
	stack.Git, stack.Entrypoint, stack.SourceFiles = src, entrypoint, nil
	stack.PklPath = filepath.Join(s.filesDir(id, src), entrypoint)
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// readGitFile reads a file of a Git stack's folder, at any depth, never through
// a link.
func readGitFile(fd int, filename string) ([]byte, error) {
	if strings.Contains(filename, "/") {
		return readKeptFile(fd, filename)
	}
	return readWorkspaceFile(fd, filename)
}

// ShownGitFiles returns, of names, the files of a Git stack's folder that can be
// shown: plain files that no link leads to. It stops at as many files and bytes
// as a workspace stack keeps, and more then says so.
func (s *FSStore) ShownGitFiles(id StackID, names []string) (shown []string, more bool, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackID(id); err != nil {
		return nil, false, err
	}
	stack, err := s.readMeta(id)
	if err != nil || stack.Git == nil {
		return nil, false, errors.New("stack not found")
	}
	fd, err := s.workspaceFD(id, stack.Git)
	if err != nil {
		return nil, false, errors.New("unsafe workspace")
	}
	defer unix.Close(fd)
	total := int64(0)
	for _, name := range names {
		if ValidateGitFile(name) != nil {
			continue
		}
		var f *os.File
		if strings.Contains(name, "/") {
			f, err = openKeptFile(fd, name, unix.O_RDONLY)
		} else {
			f, err = openWorkspaceFile(fd, name, unix.O_RDONLY)
		}
		if err != nil {
			continue
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			continue
		}
		if len(shown) == maxSourceFiles || total+info.Size() > maxSourceSize {
			more = true
			continue
		}
		total += info.Size()
		shown = append(shown, name)
	}
	return shown, more, nil
}
