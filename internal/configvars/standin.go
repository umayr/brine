package configvars

import (
	"regexp"
	"strings"
)

var (
	number = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	digit  = regexp.MustCompile(`[0-9]`)
)

// StandIn takes the place of a variable, by its name with Prefix, in a check
// that may not have its value: it has the same form, so that a recipe that
// converts it still evaluates. A recipe can say whatever it reads, in any form,
// so what it is not to say it must not be given.
func StandIn(name, value string) string {
	switch {
	case number.MatchString(value):
		return digit.ReplaceAllString(value, "1")
	case strings.EqualFold(value, "true"), strings.EqualFold(value, "false"):
		return "true"
	}
	return "<" + strings.TrimPrefix(name, Prefix) + ">"
}
