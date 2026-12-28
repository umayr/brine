package audit

import (
	"math"
	"strings"
)

// ReadAttempts is Read with each operation told once: the entry written before
// it ran is left out when its result is recorded too. The two are of one attempt
// only when they have the same op and action; an entry without an op stays. The
// offset, limit and total are of what is left. host is the ID of the host that
// filter names, or "": its entries match as well, since they hold no name.
func (s *Store) ReadAttempts(filter, host string, offset, limit int) (Page, error) {
	all, err := s.Read("", 0, math.MaxInt)
	if err != nil {
		return all, err
	}
	type attempt struct{ op, action string }
	ended := map[attempt]bool{}
	for _, e := range all.Entries {
		if e.Op != "" && e.Result != ResultStarted {
			ended[attempt{e.Op, e.Action}] = true
		}
	}
	if filter = strings.ToLower(strings.TrimSpace(filter)); filter == oldDeploy {
		filter = deploy
	}
	// Filtered after pairing, so that a filter that misses a result does not
	// show its operation as still running.
	page := Page{Status: all.Status}
	for _, e := range all.Entries {
		if e.Result == ResultStarted && ended[attempt{e.Op, e.Action}] || filter != "" && !e.matches(filter) && (host == "" || e.Host != host) {
			continue
		}
		if page.Total >= offset && len(page.Entries) < limit {
			page.Entries = append(page.Entries, e)
		}
		page.Total++
	}
	return page, nil
}
