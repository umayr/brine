//go:build linux || darwin

package coordination

// Note keeps the record of work done without Admit by a process that holds the
// stack's lock through WaitStack, such as the dill command deleting volumes. It
// is read and settled as any request is, and never blocks the stack.
func (s *State) Note(r RequestRecord) error {
	if !hexID(r.ID, 32) || r.Stack == "" || r.Engine == "" {
		return ErrRequestInvalid
	}
	r.Version = requestVersion
	return s.writeRequest(r)
}
