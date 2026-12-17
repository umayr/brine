//go:build linux || darwin

package coordination

// Sign returns a keyed hash of data, comparable only within this state folder.
func (s *State) Sign(data []byte) string { return s.token("review", string(data)) }
