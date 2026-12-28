package store

// newNameStore is NewFSStore with each new stack's ID its name, so that a test
// can say which stack it means.
func newNameStore(dir string) (*FSStore, error) {
	st, err := NewFSStore(dir)
	if err == nil {
		st.SetNewID(func(name string) StackID { return StackID(name) })
	}
	return st, err
}
