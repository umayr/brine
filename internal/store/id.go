package store

// StackID is what a stack is known by in everything Brine keeps: the name of
// its folder under stacks/, and the key of every record about it. It never
// changes, and that of a deleted stack is not used again. People see and type
// the stack's name, which is also what a host knows it by.
type StackID string

// TmpID and TmpName stand where a package does not have the other one yet.
func TmpID(name string) StackID { return StackID(name) }
func TmpName(id StackID) string { return string(id) }
