package findings

// What tells one finding from another while the same thing lasts, which is what
// hiding one goes by.

import "cmp"

// Identity is what a finding is of: its kind and its subject. It holds nothing
// that changes while the same thing is wrong.
type Identity struct {
	Kind Kind `json:"kind"`
	// Stack is the stack's ID, or its "host/name" where it has none.
	Stack   string `json:"stack,omitempty"`
	Host    string `json:"host,omitempty"`
	Service string `json:"service,omitempty"`
	Job     string `json:"job,omitempty"`
	// Name is what tells apart those of no stack and no host.
	Name string `json:"name,omitempty"`
}

// OfContainersKind stands in an Identity for every kind that containers make:
// which of them a stack is told by changes with its worst container, and is in
// the occurrence.
const OfContainersKind Kind = "containers"

// Identity is f's. Which time it is of is its Occurrence.
func (f Finding) Identity() Identity {
	s := f.Subject
	id := Identity{Kind: f.Kind, Stack: cmp.Or(string(s.StackID), s.Stack), Host: s.Host, Service: s.Service, Job: s.Job}
	switch {
	case f.OfContainers:
		// The service is set only while one container is named.
		id.Kind, id.Service = OfContainersKind, ""
		if id.Stack == "" {
			id.Name = s.Project + "/" + s.Name
		}
	case id.Stack == "" && id.Host == "":
		id.Name = s.Name
	}
	return id
}

// Worse reports whether s is worse than than.
func (s Severity) Worse(than Severity) bool { return s.rank() < than.rank() }
