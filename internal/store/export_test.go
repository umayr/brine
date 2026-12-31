package store

import "github.com/umayr/brine/internal/durable"

// AtEachStep calls at between the steps that a change of a stack's files takes:
// before and after each file, and on both sides of each write of the metadata.
func AtEachStep(s *FSStore, at func()) {
	metaWriteFault = func(*Stack) error { at(); return nil }
	s.metadataSync = func(fd int) error {
		err := durable.Fsync(fd)
		at()
		return err
	}
	s.SetMetadataObserver(func(MetadataChange) (MetadataCommit, error) {
		at()
		return MetadataCommit{Done: func(error) { at() }}, nil
	})
}
