package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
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

// Pkl's words for a setting that a template declares and a stack left out name
// lines of the template and of the schema, none of them the one to change. The
// first frame declares the property, and for a setting it is one of a module.
var (
	undefined   = regexp.MustCompile("Tried to read property `(\\w+)` but its value is undefined")
	ofModule    = regexp.MustCompile(`(?m)^at [\w.-]+#(\w+) \(`)
	amendsStart = regexp.MustCompile(`(?m)^[ \t]*amends\b`)
)

// missingSetting is a report of Pkl's as the problem of the stack's file, when
// it is that a setting was left out. path is the file evaluated, and file what
// the stack calls it.
func missingSetting(report []byte, path, file string) (*EvaluatorError, bool) {
	read, declared := undefined.FindSubmatch(report), ofModule.FindSubmatch(report)
	if read == nil || declared == nil || !bytes.Equal(read[1], declared[1]) {
		return nil, false
	}
	line := 1
	source, _ := os.ReadFile(path) // the first line, where it cannot be read
	if at := amendsStart.FindIndex(source); at != nil {
		line += bytes.Count(source[:at[0]], []byte("\n"))
	}
	text := fmt.Sprintf("%q has no value. Set it in %s.", read[1], file)
	return &EvaluatorError{Err: errors.New(text), Diagnostics: []Diagnostic{{File: file, Line: line, Message: text}}}, true
}
