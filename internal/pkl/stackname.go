package pkl

import (
	"regexp"
	"strconv"
)

var (
	// A recipe's own name stands at the start of a line; names inside its
	// blocks are indented, as pkl format writes them.
	nameLine = regexp.MustCompile(`(?m)^name[ \t]*=[ \t]*"([^"\\\n]*)"`)
	// The clauses a module begins with, before its properties.
	headLine = regexp.MustCompile(`(?m)^(?:amends|extends|import)\b.*$`)
)

// WithStackName gives the recipe src the stack's name, where it has none or the
// placeholder "my-app". A name that someone chose stays.
func WithStackName(src, name string) string {
	if name == "" {
		return src
	}
	line := "name = " + strconv.Quote(name)
	if at := nameLine.FindStringSubmatchIndex(src); at != nil {
		if own := src[at[2]:at[3]]; own != "" && own != "my-app" {
			return src
		}
		return src[:at[0]] + line + src[at[1]:]
	}
	heads := headLine.FindAllStringIndex(src, -1)
	if heads == nil {
		return src // not a recipe
	}
	end := heads[len(heads)-1][1]
	return src[:end] + "\n\n" + line + src[end:]
}
