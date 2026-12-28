package store

import (
	"fmt"
	"regexp"
)

// StackID is what a stack is known by in everything Brine keeps: the name of
// its folder under stacks/, and the key of every record about it. It never
// changes, and that of a deleted stack is not used again. People see and type
// the stack's name, which is also what a host knows it by.
type StackID string

// An ID that Brine makes starts with a character no name may start with, and
// has no upper case, so that two never share a folder. A stack made before
// stacks had IDs has its name of then as its ID.
var newIDRe = regexp.MustCompile(`^_[0-9a-f]{32}$`)

// ValidateStackID is the rule for an ID read from a record or a folder's name.
func ValidateStackID(id StackID) error {
	if newIDRe.MatchString(string(id)) || ValidateStackName(string(id)) == nil {
		return nil
	}
	return fmt.Errorf("invalid stack id %q", id)
}

// TmpID and TmpName stand where a package does not have the other one yet.
func TmpID(name string) StackID { return StackID(name) }
func TmpName(id StackID) string { return string(id) }
