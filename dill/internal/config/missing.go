package config

import (
	"regexp"
	"strconv"
)

// Pkl says of a service or job with no image only which property is undefined,
// with its own source and the path of a temporary file around it. The path it
// was rendering names the owner.
var (
	imageUndefined = regexp.MustCompile("Tried to read property `image` but its value is undefined")
	imageOwner     = regexp.MustCompile("rendering path `config\\.(services|jobs)\\[(.*?)\\](\\.[A-Za-z]+)?\\.image`")
)

// missingImage is a report of Pkl's in plain words, when it is that an image was
// left out.
func missingImage(report []byte) (string, bool) {
	owner := imageOwner.FindSubmatch(report)
	if owner == nil || !imageUndefined.Match(report) {
		return "", false
	}
	kind := "Service"
	if string(owner[1]) == "jobs" {
		kind = "Job"
	}
	name := string(owner[2])
	if unquoted, err := strconv.Unquote(name); err == nil {
		name = unquoted
	}
	text := kind + " " + strconv.Quote(name)
	if part := string(owner[3]); part != "" {
		text += ": its " + part[1:]
	}
	return text + " has no image. Add one, such as image = \"nginx:1.27\".", true
}
