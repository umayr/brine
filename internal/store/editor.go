package store

import (
	"path"
	"strings"
)

// IsNestedModule reports a Pkl module below the top level. It is read and
// written by the local editor methods, which only open one that exists; the
// general file, create, delete and entrypoint APIs keep their existing rules. A
// plain file below the top level, such as conf/nginx.conf, is one of the stack's
// files like any other.
func IsNestedModule(filename string) bool {
	return strings.Contains(filename, "/") && IsPklFile(path.Base(filename))
}

// ReadEditorFile reads one of a stack's files as Brine's editor does.
func (s *FSStore) ReadEditorFile(stack, filename string) (string, error) {
	if !IsNestedModule(filename) {
		return s.ReadFile(stack, filename)
	}
	return s.ReadLocalEditorFile(stack, filename)
}

// WriteEditorFile writes one of a stack's files as Brine's editor does.
func (s *FSStore) WriteEditorFile(stack, filename, content string) error {
	if !IsNestedModule(filename) {
		return s.WriteFile(stack, filename, content)
	}
	return s.WriteLocalEditorFile(stack, filename, content)
}
