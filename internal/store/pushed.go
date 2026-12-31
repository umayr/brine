package store

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
)

// ErrSourceLimit is more than a workspace stack may keep.
var ErrSourceLimit = fmt.Errorf("a stack keeps at most %d files and %d MiB of source", maxSourceFiles, maxSourceSize>>20)

func errNoEntrypoint(entrypoint string) error {
	return fmt.Errorf("the entrypoint %s is not among the files", entrypoint)
}

func errBinaryPkl(filename string) error {
	return fmt.Errorf("%s is Pkl, which is text", filename)
}

// CheckPushed refuses files that may not take the place of was, all of a
// workspace stack's source, when they come as a whole with a push: what a save in
// the editor refuses, a name that looks like a secret, and the removal of a file,
// which the editor asks a person to confirm. It looks at names and content only;
// ReplaceFiles still refuses what stands against them in the stack's folder.
func CheckPushed(stack *Stack, was, next map[string]string) error {
	size := 0
	for _, text := range next {
		size += len(text)
	}
	if len(next) > maxSourceFiles || size > maxSourceSize {
		return ErrSourceLimit
	}
	entrypoint := stack.EffectiveEntrypoint()
	if _, ok := next[entrypoint]; !ok {
		return errNoEntrypoint(entrypoint)
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		text, had := was[name]
		if had && text == next[name] {
			continue
		}
		// A module below the top level is edited where it is, and not made.
		if !had || !IsNestedModule(name) {
			if err := validateFilenameFor(stack, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		if LooksSecret(name) {
			return SecretName(name)
		}
		if IsPklFile(path.Base(name)) && IsBinary([]byte(next[name])) {
			return errBinaryPkl(name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(was)) {
		if _, stays := next[name]; !stays {
			return errors.New(name + " is deleted by this push. Brine asks before it deletes a file, so delete it in Brine, then run git pull --rebase")
		}
	}
	return nil
}
