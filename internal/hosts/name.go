package hosts

import (
	"regexp"
	"strings"
)

// NameRule says which names a host can have. A name stands for its host in
// addresses, so it has nothing that needs escaping there.
const NameRule = "Use up to 64 letters, digits, dots, hyphens or underscores for the name, starting with a letter or digit."

var (
	validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	unfit     = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// ValidName reports whether a host can be given name. Whether another host has
// it is not checked here.
func ValidName(name string) bool { return validName.MatchString(name) }

// FitName is name made into one a host can have, or "" when nothing of it can
// be used.
func FitName(name string) string {
	name = strings.TrimLeft(unfit.ReplaceAllString(name, "-"), "._-")
	return strings.TrimRight(name[:min(len(name), 64)], "-")
}
