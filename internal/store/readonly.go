package store

// ListReadable is List for a tool that must not pass over what it cannot read:
// it also returns the names of the stacks that could not be read, which List
// skips.
func (s *FSStore) ListReadable() (stacks []*Stack, unreadable []string, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	folders, err := s.scan()
	if err != nil {
		return nil, nil, err
	}
	stacks = make([]*Stack, 0, len(folders))
	for _, one := range folders {
		if one.err != nil {
			unreadable = append(unreadable, one.label())
			continue
		}
		stacks = append(stacks, one.stack)
	}
	return stacks, unreadable, nil
}
