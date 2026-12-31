package store

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// ErrPartlyReplaced is a ReplaceFiles that failed and could not put everything
// back.
var ErrPartlyReplaced = errors.New("only some of the stack's files were replaced")

// Source reads the files of a workspace stack as a deploy sends them, by name.
func (s *FSStore) Source(id StackID) (map[string]string, error) {
	names, err := s.SourceFiles(id)
	if err != nil {
		return nil, err
	}
	return s.readSource(id, names)
}

// SourceLeft is Source of a workspace stack of which recorded files may be
// missing: what there is without them, and their names.
func (s *FSStore) SourceLeft(id StackID) (files map[string]string, missing []string, err error) {
	var notes []string
	names, err := s.files(id, true, false, &notes, &missing)
	if err != nil {
		return nil, nil, err
	}
	files, err = s.readSource(id, names)
	slices.Sort(missing)
	return files, missing, err
}

func (s *FSStore) readSource(id StackID, names []string) (map[string]string, error) {
	var err error
	files := make(map[string]string, len(names))
	for _, file := range names {
		if files[file], err = s.ReadSourceFile(id, file); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// ReplaceFiles makes files, by name, all of a workspace stack's source, with
// entrypoint among them. Where that fails it puts back what it changed. A file
// in the folder that is not source, such as one a container wrote, is neither
// removed nor written over. The caller keeps others from changing the stack.
func (s *FSStore) ReplaceFiles(id StackID, entrypoint string, files map[string]string) error {
	stack, err := s.Get(id)
	if err != nil {
		return err
	}
	if stack.Git != nil {
		return fmt.Errorf("stack %q has its files from Git", stack.Name)
	}
	if _, ok := files[entrypoint]; !ok {
		return errNoEntrypoint(entrypoint)
	}
	was, err := s.Source(id)
	if err != nil {
		return err
	}
	if err = s.replaceFiles(id, was, entrypoint, files); err == nil {
		return nil
	}
	now, readErr := s.Source(id)
	if readErr != nil || s.replaceFiles(id, now, stack.EffectiveEntrypoint(), was) != nil {
		return fmt.Errorf("%w: %w", ErrPartlyReplaced, err)
	}
	return err
}

// RestoreFiles is ReplaceFiles, which also goes ahead where the only thing
// wrong with the source is that recorded files are missing: it writes those that
// files has and forgets the others. Nothing is put back after a failure then,
// since there was no whole source to go back to.
func (s *FSStore) RestoreFiles(id StackID, entrypoint string, files map[string]string) error {
	was, missing, err := s.SourceLeft(id)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		return s.ReplaceFiles(id, entrypoint, files)
	}
	stack, err := s.Get(id)
	if err != nil {
		return err
	}
	if stack.Git != nil {
		return fmt.Errorf("stack %q has its files from Git", stack.Name)
	}
	if _, ok := files[entrypoint]; !ok {
		return errNoEntrypoint(entrypoint)
	}
	err = s.replaceFiles(id, was, entrypoint, files)
	for _, file := range missing {
		if _, back := files[file]; !back && err == nil {
			err = s.DeleteFile(id, file)
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPartlyReplaced, err)
	}
	return nil
}

// replaceFiles changes the stack's files from now to next. The entrypoint is
// written last and the one before it removed after that, so that the stack never
// names a file that is not there.
func (s *FSStore) replaceFiles(id StackID, now map[string]string, entrypoint string, next map[string]string) error {
	stack, err := s.Get(id)
	if err != nil {
		return err
	}
	before := stack.EffectiveEntrypoint()
	remove := func(file string) error {
		_, was := now[file]
		if _, stays := next[file]; !was || stays {
			return nil
		}
		if IsNestedModule(file) {
			return s.changeNestedModule(id, file, nil)
		}
		return s.DeleteFile(id, file)
	}
	write := func(file string) error {
		text := next[file]
		if was, ok := now[file]; ok && was == text {
			return nil
		}
		switch {
		case IsNestedModule(file):
			return s.changeNestedModule(id, file, &text)
		case !IsPklFile(path.Base(file)) && IsBinary([]byte(text)):
			return s.WriteFileBytes(id, file, []byte(text))
		}
		return s.WriteFile(id, file, text)
	}
	// What goes makes room first: the limits are of what is there.
	for _, file := range slices.Sorted(maps.Keys(now)) {
		if file != before {
			if err := remove(file); err != nil {
				return err
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(next)) {
		if file != entrypoint {
			if err := write(file); err != nil {
				return err
			}
		}
	}
	if err := write(entrypoint); err != nil {
		return err
	}
	if entrypoint == before {
		return nil
	}
	if err := s.SetEntrypoint(id, entrypoint); err != nil {
		return err
	}
	return remove(before)
}

// changeNestedModule makes or replaces a module below the top level, which the
// editor only opens, or removes it where text is nil.
func (s *FSStore) changeNestedModule(id StackID, filename string, text *string) (resultErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := nestedComponents(filename); err != nil {
		return err
	}
	stack, err := s.readMeta(id)
	if err != nil {
		return err
	}
	fd, err := s.workspaceFD(id, nil)
	if err != nil {
		return errors.New("unsafe workspace")
	}
	defer unix.Close(fd)
	if text != nil {
		if _, err := readNestedSource(fd, filename); errors.Is(err, unix.ENOENT) {
			if err := checkSourceWrite(fd, stack, filename, len(*text), false); err != nil {
				return err
			}
		}
	}
	stack.UpdatedAt = time.Now()
	commit, err := s.prepareMetadata(stack, "write", id)
	if err != nil {
		return err
	}
	defer func() { commit.Done(resultErr) }()
	if text == nil {
		err = removeKeptFile(fd, filename)
	} else {
		err = writeKeptFile(fd, filename, []byte(*text))
	}
	if err != nil {
		return fmt.Errorf("change %q: %w", filename, err)
	}
	return s.writeMetaRaw(stack)
}
