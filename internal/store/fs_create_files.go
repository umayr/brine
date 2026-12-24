package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// FilesCreator registers a new stack with several files at once.
type FilesCreator interface {
	// CreateFiles writes every file or no stack, and never touches a stack that
	// exists. entrypoint is one of the files.
	CreateFiles(name, entrypoint string, files map[string]string) (*Stack, error)
}

// PreparedCreator creates a stack after something else it needs is in place.
type PreparedCreator interface {
	// CreateFilesPrepared is CreateFiles that calls prepare when the stack is
	// ready and not yet published. An error from it leaves no stack. prepare
	// must not call the stack store.
	CreateFilesPrepared(name, entrypoint string, files map[string]string, prepare func(*Stack) error) (*Stack, error)
}

// CreateFiles builds the stack's folder aside and moves it into place without
// replacing anything, so a stack is never seen with only some of its files.
func (s *FSStore) CreateFiles(name, entrypoint string, files map[string]string) (*Stack, error) {
	return s.CreateFilesPrepared(name, entrypoint, files, nil)
}

// CreateFilesPrepared implements [PreparedCreator].
func (s *FSStore) CreateFilesPrepared(name, entrypoint string, files map[string]string, prepare func(*Stack) error) (*Stack, error) {
	return s.createFiles(name, entrypoint, files, false, prepare)
}

// createFiles creates the stack. agent marks every file as one an agent wrote:
// see AgentSource.
func (s *FSStore) createFiles(name, entrypoint string, files map[string]string, agent bool, prepare func(*Stack) error) (result *Stack, resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ValidateStackName(name); err != nil {
		return nil, err
	}
	if _, ok := files[entrypoint]; !ok {
		return nil, fmt.Errorf("entrypoint %q is not among the files", entrypoint)
	}
	if err := s.sourceInterrupted(name); err != nil {
		return nil, err
	}
	dir := s.stackDir(name)
	exists := fmt.Errorf("stack %q already exists", name)
	if _, err := os.Lstat(dir); err == nil {
		return nil, exists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("inspect stack %q: %w", name, err)
	}
	stage, err := os.MkdirTemp(s.dataDir, ".stack-new-")
	if err != nil {
		return nil, fmt.Errorf("create stack dir: %w", err)
	}
	defer os.RemoveAll(stage) // gone once renamed
	for filename, content := range files {
		if err := validateFilename(filename); err != nil {
			return nil, err
		}
		if err := writeFilePrivate(filepath.Join(stage, filename), []byte(content)); err != nil {
			return nil, fmt.Errorf("write %s: %w", filename, err)
		}
	}
	now := time.Now()
	stack := &Stack{Name: name, CreatedAt: now, UpdatedAt: now, PklPath: filepath.Join(dir, entrypoint), Entrypoint: entrypoint, AutoRollback: true}
	if agent {
		before := map[string]string{}
		for filename := range files {
			before[filename] = SourceMark("", false)
		}
		stack.agentWrote(before)
	}
	commit, err := s.prepareMetadata(stack, "write", name)
	if err != nil {
		return nil, err
	}
	defer func() { commit.Done(resultErr) }()
	// After the observer has set the event head, as in any write of metadata.
	meta, err := json.MarshalIndent(stack, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFilePrivate(filepath.Join(stage, "meta.json"), meta); err != nil {
		return nil, fmt.Errorf("write meta: %w", err)
	}
	if prepare != nil {
		if err := prepare(stack); err != nil {
			return nil, err
		}
	}
	if err := renameNoReplace(stage, dir); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, exists
		}
		return nil, fmt.Errorf("create stack dir: %w", err)
	}
	if err := s.syncInventory(); err != nil {
		return nil, err
	}
	return stack, nil
}
