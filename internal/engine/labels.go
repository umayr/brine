package engine

// Withheld stands where a label's value is kept from the reader.
const Withheld = "(hidden)"

// LabelNames is c with its labels named and their values withheld. Labels are
// written in a stack's source and can carry what is in it, such as a password
// hash for a reverse proxy. c and its labels are left as they are.
func (c ContainerInfo) LabelNames() ContainerInfo {
	if c.Labels == nil {
		return c
	}
	names := make(map[string]string, len(c.Labels))
	for name := range c.Labels {
		names[name] = Withheld
	}
	c.Labels = names
	return c
}
