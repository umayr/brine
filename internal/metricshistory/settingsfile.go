package metricshistory

// Fix keeps days of history, as the settings file says. The saved number is not
// written over.
func (s *Store) Fix(days int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keep = days
}
