package audit

// Actions are the names an entry's action can have, but for the steps of a
// move, which are "stack.move." and the step. A name can be there twice.
func Actions() []string {
	// Those of no route.
	out := []string{Unmapped, Unmatched, ActionRecovered, refusedRead, ingressAction, "auth.sso", "audit.export", "static.request", "second-factor.reset", "host.upgrade"}
	for _, rule := range Routes {
		out = append(out, rule.Action)
	}
	return out
}
