package dill

import (
	"regexp"
	"strings"
)

// outsideRootPattern is the line Pkl writes when a recipe loads a module or
// reads a resource outside the folder it was given. The path in it is where
// that folder was copied to, which means nothing to the person.
var outsideRootPattern = regexp.MustCompile("Refusing to (?:load module|read resource) `[^`]*` because it is not within the root directory")

// sourceLine is a line of the recipe as Pkl quotes it under an error: "1 | text".
var sourceLine = regexp.MustCompile(`^\s*\d+ \| (.+)$`)

// OutsideFolder rewrites Pkl's refusal of a file outside the stack's folder in
// Brine's words: the stack's folder and the line of the recipe that reads it,
// never the path the folder was copied to. It reports false for any other
// message, which is then shown as it was.
func OutsideFolder(message, folder string) (string, bool) {
	loc := outsideRootPattern.FindStringIndex(message)
	if loc == nil {
		return "", false
	}
	var text strings.Builder
	text.WriteString("The recipe reads a file outside its stack's folder, " + folder)
	for line := range strings.SplitSeq(message[loc[1]:], "\n") {
		if m := sourceLine.FindStringSubmatch(line); m != nil {
			text.WriteString(", in: " + strings.TrimSpace(m[1]))
			break
		}
	}
	return text.String() + ". Move the file into that folder and import it from there; a stack from Git can also import the .pkl files of its repository", true
}

// IsOutsideFolder reports whether message is Pkl's refusal of a file outside
// the folder it was given.
func IsOutsideFolder(message string) bool { return outsideRootPattern.MatchString(message) }
