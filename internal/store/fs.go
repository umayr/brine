package store

import (
	"bytes"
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
// Layout: {dataDir}/stacks/{name}/compose.pkl  (default entrypoint)
//
//	{dataDir}/stacks/{name}/meta.json
type FSStore struct {
	dataDir          string
	mu               sync.RWMutex
	metadataObserver MetadataObserver
	metadataSync     func(int) error // test-only directory sync fault injection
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
	return &FSStore{dataDir: dataDir}, nil
}

func (s *FSStore) stackDir(name string) string {
	return filepath.Join(s.dataDir, "stacks", name)
}

// repoDir is where the git clone lives for a git-backed stack.
func (s *FSStore) repoDir(name string) string {
	return filepath.Join(s.stackDir(name), "repo")
}

// filesDir returns the directory that holds .pkl files for a stack.
// For local stacks this is stackDir; for git-backed stacks it is repo/{folder}.
func (s *FSStore) filesDir(name string, git *GitSource) string {
	if git == nil {
		return s.stackDir(name)
	}
	return filepath.Join(s.repoDir(name), git.Folder)
}

func (s *FSStore) metaPath(name string) string {
	return filepath.Join(s.stackDir(name), "meta.json")
}

// entrypointOrDefault returns ep if non-empty, otherwise "compose.pkl".
func entrypointOrDefault(ep string) string {
	if ep == "" {
		return "compose.pkl"
	}
	return ep
}

func (s *FSStore) readMeta(name string) (*Stack, error) {
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	fd, err := s.stackFD(name)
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
	stack.ID, stack.Name = StackID(name), name
	if err := validateFilename(entrypointOrDefault(stack.Entrypoint)); err != nil {
		return nil, fmt.Errorf("%w: stack %q metadata: %w", ErrStackUnreadable, name, err)
	}
	if stack.Git != nil {
		if err := validateFolder(stack.Git.Folder); err != nil {
			return nil, fmt.Errorf("%w: stack %q metadata: %w", ErrStackUnreadable, name, err)
		}
	}
	// Recompute the entrypoint path from the current data directory so that a
	// moved data dir (or a containerised brine) does not keep stale absolute paths.
	stack.PklPath = filepath.Join(s.filesDir(name, stack.Git), entrypointOrDefault(stack.Entrypoint))
	return &stack, nil
}

func (s *FSStore) writeMeta(stack *Stack) (resultErr error) {
	commit, e := s.prepareMetadata(stack, "write", stack.Name)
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
	fd, err := s.stackFD(stack.Name)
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
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(filepath.Join(s.dataDir, "stacks"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read stacks dir: %w", err)
	}
	stacks := make([]*Stack, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if ValidateStackName(entry.Name()) != nil {
			continue // ignore directories that are not valid stack names
		}
		stack, err := s.readMeta(entry.Name())
		if err != nil {
			continue // Unreadable names these; nothing may act on them
		}
		stacks = append(stacks, stack)
	}
	return stacks, nil
}

// Find is the one place that turns what a person or an address says, a stack's
// name, into the stack. Everything else is by ID.
func (s *FSStore) Find(name string) (*Stack, error) {
	return s.Get(name)
}

func (s *FSStore) Get(name string) (*Stack, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	stack, err := s.readMeta(name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("stack %q %w", name, ErrStackNotFound)
		}
		return nil, err
	}
	return stack, nil
}

// Create registers a stack with its compose.pkl. Like CreateFiles, it is never
// seen half made.
func (s *FSStore) Create(name, pklContent string) (*Stack, error) {
	return s.CreateFiles(name, "compose.pkl", map[string]string{"compose.pkl": pklContent})
}

func (s *FSStore) Update(name, pklContent string) (result *Stack, resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return nil, fmt.Errorf("read stack %q metadata: %w", name, err)
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return nil, fmt.Errorf("stack %q is read-only (git-backed): %w", name, ErrReadOnly)
	}
	ep := entrypointOrDefault(stack.Entrypoint)
	fd, err := s.workspaceFD(name, stack.Git)
	if err != nil {
		return nil, fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	stack.UpdatedAt = time.Now()
	commit, e := s.prepareMetadata(stack, "write", name)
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

func (s *FSStore) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	if _, err := s.readMeta(name); err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	commit, e := s.prepareMetadata(nil, "delete", name)
	if e != nil {
		return e
	}
	err := os.RemoveAll(s.stackDir(name))
	if err == nil {
		err = s.syncInventory()
	}
	commit.Done(err)
	return err
}

func (s *FSStore) ReadPkl(name string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return "", err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return "", fmt.Errorf("stack %q not found", name)
	}
	ep := entrypointOrDefault(stack.Entrypoint)
	fd, err := s.workspaceFD(name, stack.Git)
	if err != nil {
		return "", fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	data, err := readWorkspaceFile(fd, ep)
	if err != nil {
		return "", fmt.Errorf("read pkl for %q: %w", name, err)
	}
	return string(data), nil
}

// Files returns the addressable root .pkl filenames within the stack's files directory.
func (s *FSStore) Files(name string) ([]string, error) { return s.files(name, false, false, nil) }

// SourceFiles is Files for sending the stack's files to be deployed. A file it
// cannot open, such as a link or one nobody can read, is an error that names
// the file and nothing else, where Files leaves it out of the list: a deploy
// that quietly lacks a file can come out different, not only fail.
func (s *FSStore) SourceFiles(name string) ([]string, error) {
	files, _, err := s.SourceReport(name)
	return files, err
}

// SourceReport is SourceFiles with what the search left out: a folder of the
// stack with more entries than can be searched, in which no module was found, is
// taken for data and named in a note, which the review shows.
func (s *FSStore) SourceReport(name string) (files, notes []string, err error) {
	files, err = s.files(name, true, false, &notes)
	return files, notes, err
}

// GitSourceFiles is SourceFiles for a Git stack's own files, the ones Brine's
// editor wrote beside the tracked ones. A link is listed without being opened,
// since the archive decides whether it stays inside the folder; a file that is
// not a link and cannot be opened is an error naming it.
func (s *FSStore) GitSourceFiles(name string) ([]string, error) {
	return s.files(name, true, true, nil)
}

func (s *FSStore) files(name string, strict, keepLinks bool, notes *[]string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return nil, fmt.Errorf("stack %q not found", name)
	}
	fd, err := s.workspaceFD(name, stack.Git)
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
		if !e.IsDir() && validateFilenameFor(stack, e.Name()) == nil && (stack.Git != nil || isPklName(e.Name()) || stack.kept(e.Name())) {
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
	if stack.Git == nil {
		for _, kept := range stack.SourceFiles {
			if !strings.Contains(kept, "/") {
				continue
			}
			f, err := openKeptFile(fd, kept, unix.O_RDONLY)
			if err != nil {
				if strict {
					return nil, fmt.Errorf("%s is recorded as a file of this stack but cannot be read", kept)
				}
				continue
			}
			f.Close()
			files = append(files, kept)
		}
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
func (s *FSStore) ReadSourceFile(name, filename string) (string, error) {
	if !strings.Contains(filename, "/") {
		return s.ReadFile(name, filename)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return "", err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return "", fmt.Errorf("stack %q not found", name)
	}
	if stack.Git != nil {
		return "", fmt.Errorf("invalid module path")
	}
	fd, err := s.workspaceFD(name, nil)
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
func (s *FSStore) ReadFile(name, filename string) (string, error) {
	data, err := s.ReadFileBytes(name, filename)
	return string(data), err
}

// ReadFileBytes returns the content of a file within a stack, byte for byte.
func (s *FSStore) ReadFileBytes(name, filename string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return nil, fmt.Errorf("stack %q not found", name)
	}
	if err := validateFilenameFor(stack, filename); err != nil {
		return nil, err
	}
	if stack.Git == nil && !isPklName(filename) && !stack.kept(filename) {
		return nil, errNotKept(filename)
	}
	fd, err := s.workspaceFD(name, stack.Git)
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
func (s *FSStore) ReadGitFile(name, filename string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	stack, err := s.readMeta(name)
	if err != nil || stack.Git == nil {
		return nil, fmt.Errorf("stack %q not found", name)
	}
	if err := validateSourceFilename(filename); err != nil && validateFilename(filename) != nil {
		return nil, err
	}
	fd, err := s.workspaceFD(name, stack.Git)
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
func (s *FSStore) WriteFile(name, filename, content string) error {
	return s.writeFile(name, filename, []byte(content), false)
}

// WriteFileBytes is WriteFile for a plain file of a workspace stack that may
// hold any bytes, such as a certificate or a keystore. Pkl is always text.
func (s *FSStore) WriteFileBytes(name, filename string, data []byte) error {
	return s.writeFile(name, filename, data, true)
}

// IsBinary reports whether data is not text: not valid UTF-8, or holding a NUL.
func IsBinary(data []byte) bool { return !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 }

func (s *FSStore) writeFile(name, filename string, content []byte, binary bool) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if err := validateFilenameFor(stack, filename); err != nil {
		return err
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", name)
	}
	if binary && stack.Git != nil {
		return fmt.Errorf("a Git stack's files come from Git")
	}
	fd, err := s.workspaceFD(name, stack.Git)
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
			return fmt.Errorf("%s is Pkl, which is text", filename)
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
		f, err := openWorkspaceFile(fd, filename, unix.O_RDONLY)
		if errors.Is(err, unix.ENOENT) {
			stack.keep(filename)
		} else if err == nil {
			f.Close()
		}
	}
	stack.UpdatedAt = time.Now()
	commit, e := s.prepareMetadata(stack, "write", name)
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
func (s *FSStore) DeleteFile(name, filename string) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if err := validateFilenameFor(stack, filename); err != nil {
		return err
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", name)
	}
	if entrypointOrDefault(stack.Entrypoint) == filename {
		return fmt.Errorf("cannot delete the entrypoint file %q", filename)
	}
	fd, err := s.workspaceFD(name, stack.Git)
	if err != nil {
		return fmt.Errorf("unsafe workspace")
	}
	defer unix.Close(fd)
	if stack.Git == nil && !isPklName(filename) && !stack.kept(filename) {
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
	commit, e := s.prepareMetadata(stack, "write", name)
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
func (s *FSStore) SetEntrypoint(name, filename string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	if err := validateFilename(filename); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if stack.Git != nil && stack.Git.ReadOnly {
		return fmt.Errorf("stack %q is read-only (git-backed)", name)
	}
	dir := s.filesDir(name, stack.Git)
	fd, err := s.workspaceFD(name, stack.Git)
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

// SetHost sets the paired host a stack deploys to, or "" for this machine.
func (s *FSStore) SetHost(name, host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	if host != "" && !ValidHostID(host) {
		return fmt.Errorf("invalid host id")
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if stack.Host == host {
		return nil
	}
	stack.Host = host
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// SetAutoRollback sets Stack.AutoRollback.
func (s *FSStore) SetAutoRollback(name string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if stack.AutoRollback == on {
		return nil
	}
	stack.AutoRollback = on
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}

// CreateFromGit registers a new git-backed stack. The repo must already
// be cloned at {stackDir}/repo/ by the caller.
func (s *FSStore) CreateFromGit(name string, src *GitSource, entrypoint string) (*Stack, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	if _, err := os.Stat(s.metaPath(name)); err == nil {
		return nil, &ExistsError{name}
	}
	stackFD, err := s.stackFD(name)
	if err != nil {
		return nil, fmt.Errorf("unsafe stack directory")
	}
	unix.Close(stackFD)
	filesDir := s.filesDir(name, src)
	pklPath := filepath.Join(filesDir, entrypoint)
	// Verify the entrypoint exists in the cloned repo.
	fd, err := s.workspaceFD(name, src)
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
		ID:         StackID(name),
		Name:       name,
		CreatedAt:  now,
		UpdatedAt:  now,
		PklPath:    pklPath,
		Entrypoint: entrypoint,
		Git:        src,

		AutoRollback: true,
	}
	if err := s.writeMeta(stack); err != nil {
		_ = os.RemoveAll(s.stackDir(name))
		return nil, fmt.Errorf("write meta: %w", err)
	}
	return stack, nil
}

// UpdateGitStatus records the result of the most recent git pull.
func (s *FSStore) UpdateGitStatus(name, commit, syncErr string, syncTime time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if stack.Git == nil {
		return fmt.Errorf("stack %q is not git-backed", name)
	}
	stack.Git.LastSyncAt = &syncTime
	if syncErr == "" {
		stack.Git.LastCommit = commit
	}
	stack.Git.SyncError = syncErr
	return s.writeMeta(stack)
}

// UpdateGitSource updates the mutable configuration fields of a git-backed stack.
func (s *FSStore) UpdateGitSource(name string, src *GitSource) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("git source is required")
	}
	if err := validateFolder(src.Folder); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
	}
	if stack.Git == nil {
		return fmt.Errorf("stack %q is not git-backed", name)
	}
	// A stack added from a repository follows that repository's settings.
	if was := stack.Git; was.Repository != "" && (src.Repository != was.Repository || src.URL != was.URL || src.Branch != was.Branch || src.Folder != was.Folder || src.ReadOnly != was.ReadOnly || src.Submodules != was.Submodules) {
		return ErrRepositorySource
	}
	fd, err := s.workspaceFD(name, src)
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
func (s *FSStore) RepoDir(name string) (string, error) {
	if err := ValidateStackName(name); err != nil {
		return "", err
	}
	fd, err := s.stackFD(name)
	if os.IsNotExist(err) {
		return s.repoDir(name), nil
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
	return s.repoDir(name), nil
}

// SetApproval sets Stack.Approval. Setting what is already set keeps who set it.
func (s *FSStore) SetApproval(name string, required bool, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return fmt.Errorf("stack %q not found", name)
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
func (s *FSStore) SwitchToGit(name string, src *GitSource, entrypoint string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return err
	}
	if err := validateFolder(src.Folder); err != nil {
		return err
	}
	if err := validateFilename(entrypoint); err != nil {
		return err
	}
	stack, err := s.readMeta(name)
	if err != nil {
		return err
	}
	if stack.Git != nil {
		return fmt.Errorf("stack %q already takes its source from Git", name)
	}
	stack.Git, stack.Entrypoint, stack.SourceFiles = src, entrypoint, nil
	stack.PklPath = filepath.Join(s.filesDir(name, src), entrypoint)
	stack.UpdatedAt = time.Now()
	return s.writeMeta(stack)
}
