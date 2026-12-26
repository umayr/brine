package dill

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/pkl"
)

// MaxComposeBytes is the largest Compose file Brine converts.
const MaxComposeBytes = host.MaxComposeBytes

// PodmanOnDocker is the comment of a recipe for a running Quadlet app whose
// stack is for Docker.
const PodmanOnDocker = "These files run under Podman, and this stack is for Docker, which does not have their volumes."

// ComposeRequest is a Compose file, or Quadlet files, to make a stack's recipe
// from.
type ComposeRequest struct {
	Compose string
	// Name is the stack's, which the recipe takes.
	Name string
	// Running says the stack already runs under Compose, Portainer or systemd:
	// its volumes are then used by their real names, under Project for Compose.
	Running bool
	Project string
	// Folder is the running stack's folder on the target, of the Compose file or
	// of the Quadlet files.
	Folder string
	// EnvFiles holds the text of the files env_file names, by name.
	EnvFiles map[string]string
}

// ConvertCompose makes the recipe for a stack on the given engine. It stores
// nothing and asks no target. Its error is [host.ComposeProblems], or a plain
// sentence that holds nothing from the file.
func ConvertCompose(r ComposeRequest, engine string) (host.ComposeResult, error) {
	var none host.ComposeResult
	// A browser sends a form's line endings as CRLF.
	text := strings.ReplaceAll(r.Compose, "\r\n", "\n")
	files, size := map[string]string{}, len(text)
	for name, content := range r.EnvFiles {
		files[name] = strings.ReplaceAll(content, "\r\n", "\n")
		size += len(files[name])
	}
	quadlet := host.IsQuadlet(text)
	switch {
	case strings.TrimSpace(text) == "":
		return none, errors.New("Paste or choose a Compose file.")
	case size > MaxComposeBytes:
		return none, errors.New("The Compose file and env files are larger than 1 MiB together.")
	case quadlet && r.Running && strings.TrimSpace(r.Folder) == "" && !hasFolder(text):
		return none, errors.New("Give the folder these Quadlet files are in on the target, such as /etc/containers/systemd or /home/you/.config/containers/systemd.")
	case !quadlet && r.Running && r.Project != "" && !host.ValidComposeProject(r.Project):
		return none, errors.New("A Compose project name has lowercase letters, digits, - and _, and starts with a letter or digit.")
	}
	options := host.ComposeOptions{Name: r.Name, Engine: cmp.Or(engine, "docker"), PinVolumes: r.Running,
		VariablePrefix: configvars.Prefix, EnvFiles: files}
	if r.Running {
		options.Project = r.Project
		if options.ProjectDir = strings.TrimSpace(r.Folder); len(options.ProjectDir) > 1 {
			options.ProjectDir = strings.TrimRight(options.ProjectDir, "/")
		}
	}
	if quadlet && r.Running && options.Engine == "docker" {
		options.Comments = []string{PodmanOnDocker}
	}
	var result host.ComposeResult
	var err error
	if quadlet {
		result, err = host.ConvertQuadlet(host.SplitQuadlet(text), pkl.SchemaURI, options)
	} else {
		result, err = host.ConvertCompose(text, pkl.SchemaURI, options)
	}
	var problems host.ComposeProblems
	switch {
	case err == nil:
		if err := variablesFit(result); err != nil {
			return none, err
		}
		return result, nil
	case errors.As(err, &problems):
		return result, err
	case errors.Is(err, host.ErrComposeFolder):
		return none, errors.New("Give the folder as a plain full path on the target, such as /srv/app.")
	case errors.Is(err, host.ErrQuadletInvalid):
		return none, errors.New("These files cannot be converted. Check that no two containers use one port or name, and that they do not wait for each other in a circle.")
	case quadlet:
		return none, errors.New("These files cannot be converted. Give at most 100 Quadlet and env files, with names that are not repeated.")
	case errors.Is(err, host.ErrComposeDocuments):
		return none, errors.New("Give one YAML document: remove the --- lines and what follows them.")
	case errors.Is(err, host.ErrComposeProject), errors.Is(err, host.ErrComposeProjectRequired):
		return none, errors.New("The name: at the top of the file is not a project name. Give the project name yourself.")
	}
	return none, errors.New("This file cannot be converted. Check that it is a Compose file, that no two services use one port or container name, and that depends_on has no loop.")
}

// hasFolder reports whether every file of the text is named by its full path,
// which says where it is.
func hasFolder(text string) bool {
	return !slices.ContainsFunc(host.SplitQuadlet(text), func(f host.QuadletFile) bool { return !path.IsAbs(f.Name) })
}

// variablesFit is whether the Variables tab can take what a recipe reads: a
// variable it cannot take would never get a value.
func variablesFit(result host.ComposeResult) error {
	var unusable []string
	for _, v := range result.Variables {
		if !configvars.ValidName(v.Name) {
			unusable = append(unusable, v.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(result.Values)) {
		if len(result.Values[name]) > configvars.MaxValueBytes {
			return fmt.Errorf("The value of %s is larger than a variable can hold (16 KiB). Keep it in a file and use secrets.", name)
		}
	}
	if len(unusable) > 0 {
		return fmt.Errorf("Brine cannot hold these variables: %s. A variable's name has capital letters, digits and _, starts with a letter and is at most 64 long. Rename them in the file.", strings.Join(unusable, ", "))
	}
	return nil
}
