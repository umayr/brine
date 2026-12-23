package dill

import (
	"cmp"
	"errors"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/pkl"
)

// MaxComposeBytes is the largest Compose file Brine converts.
const MaxComposeBytes = host.MaxComposeBytes

// ComposeRequest is a Compose file to make a stack's recipe from.
type ComposeRequest struct {
	Compose string
	// Name is the stack's, which the recipe takes.
	Name string
	// Running says the stack already runs under Compose or Portainer: its
	// volumes are then used by their real names, under Project.
	Running bool
	Project string
}

// ConvertCompose makes the recipe for a stack on the given engine. It stores
// nothing and asks no target. Its error is [host.ComposeProblems], or a plain
// sentence that holds nothing from the file.
func ConvertCompose(r ComposeRequest, engine string) (host.ComposeResult, error) {
	var none host.ComposeResult
	// A browser sends a form's line endings as CRLF.
	text := strings.ReplaceAll(r.Compose, "\r\n", "\n")
	switch {
	case strings.TrimSpace(text) == "":
		return none, errors.New("Paste or choose a Compose file.")
	case len(text) > MaxComposeBytes:
		return none, errors.New("The Compose file is larger than 1 MiB.")
	case r.Running && r.Project != "" && !host.ValidComposeProject(r.Project):
		return none, errors.New("A Compose project name has lowercase letters, digits, - and _, and starts with a letter or digit.")
	}
	options := host.ComposeOptions{Name: r.Name, Engine: cmp.Or(engine, "docker"), PinVolumes: r.Running}
	if r.Running {
		options.Project = r.Project
	}
	result, err := host.ConvertCompose(text, pkl.SchemaURI, options)
	var problems host.ComposeProblems
	switch {
	case err == nil, errors.As(err, &problems):
		return result, err
	case strings.Contains(err.Error(), "exactly one YAML document"):
		return none, errors.New("Give one YAML document: remove the --- lines and what follows them.")
	case strings.Contains(err.Error(), "project name"):
		return none, errors.New("The name: at the top of the file is not a project name. Give the project name yourself.")
	}
	return none, errors.New("This file cannot be converted. Check that it is a Compose file, that no two services use one port or container name, and that depends_on has no loop.")
}
