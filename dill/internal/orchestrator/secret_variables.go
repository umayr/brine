package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/containers/podman/v5/pkg/bindings/images"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/envhelper"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// ImageCommand is what an image runs, and what it is built for.
type ImageCommand struct {
	Entrypoint, Cmd []string
	OS, Arch        string
}

// ImageCommands reads what local images run.
type ImageCommands interface {
	ImageCommand(ctx context.Context, image string) (ImageCommand, error)
}

// helperStart is how a container with secret variables is started: through the
// helper, which its entrypoint begins with and which is mounted into it.
type helperStart struct {
	entrypoint, command []string
	mount               config.ResolvedSecret // of the helper, as one more file
}

// PrepareVariables refuses a container whose secret variables cannot be set,
// and puts the helper it needs on the host. It changes nothing of a stack.
func PrepareVariables(ctx context.Context, engine ImageCommands, image string, entrypoint, command []string, secrets []config.ResolvedSecret) error {
	_, err := throughHelper(ctx, engine, image, entrypoint, command, secrets)
	return err
}

// throughHelper is nil for a container without secret variables.
func throughHelper(ctx context.Context, engine ImageCommands, image string, entrypoint, command []string, secrets []config.ResolvedSecret) (*helperStart, error) {
	var variables []string
	var root string
	for _, s := range secrets {
		if s.Variable == "" {
			continue
		}
		variables = append(variables, s.Variable+"="+s.Name+"="+s.Target)
		// A secret file is <root>/<stack>/<name>.
		root = filepath.Dir(filepath.Dir(s.HostPath))
	}
	if len(variables) == 0 {
		return nil, nil
	}
	slices.Sort(variables)
	of, err := engine.ImageCommand(ctx, image)
	if err != nil {
		return nil, fmt.Errorf("read what image %s runs: %w", image, err)
	}
	if of.OS != "linux" {
		return nil, fmt.Errorf("secret variables need a Linux image, not %q", of.OS)
	}
	binary, err := envhelper.Binary(of.Arch)
	if err != nil {
		return nil, err
	}
	entrypoint, command = realCommand(of, entrypoint, command)
	if len(entrypoint)+len(command) == 0 {
		return nil, errors.New("secret variables need a command to start, and neither the recipe nor the image has one")
	}
	files, err := secretfiles.NewRoot(root)
	if err != nil {
		return nil, fmt.Errorf("put the helper for secret variables on the host: %w", err)
	}
	path, err := files.WriteHelper(binary)
	if err != nil {
		return nil, fmt.Errorf("put the helper for secret variables on the host: %w", err)
	}
	return &helperStart{
		entrypoint: slices.Concat([]string{config.VariableHelperTarget}, variables, []string{"--"}, entrypoint),
		command:    command,
		mount:      config.ResolvedSecret{HostPath: path, Target: config.VariableHelperTarget},
	}, nil
}

// realCommand is what the container would run without the helper. As the engine
// does, a command of the recipe's own replaces the image's, and so does an
// entrypoint.
func realCommand(of ImageCommand, entrypoint, command []string) ([]string, []string) {
	if len(entrypoint) == 0 {
		entrypoint = of.Entrypoint
		if len(command) == 0 {
			command = of.Cmd
		}
	}
	// [""] is how an entrypoint is taken away.
	if len(entrypoint) == 1 && entrypoint[0] == "" {
		entrypoint = nil
	}
	return entrypoint, command
}

// readHelper takes Dill's helper out of what a container is read to have, so
// that it is compared by what was asked of it.
func (l *LiveConfig) readHelper() {
	if l.SystemLabels[SecretFilesLabel] == "" || len(l.Entrypoint) == 0 || l.Entrypoint[0] != config.VariableHelperTarget {
		return
	}
	end := slices.Index(l.Entrypoint, "--")
	at := slices.IndexFunc(l.Volumes, func(v config.VolumeMount) bool {
		return v.Target == config.VariableHelperTarget && v.Type == "bind" && v.ReadOnly &&
			filepath.Base(filepath.Dir(v.Source)) == secretfiles.HelperDir
	})
	if end < 0 || at < 0 {
		return
	}
	l.SecretVariables = map[string]string{}
	for _, v := range l.Entrypoint[1:end] {
		variable, rest, _ := strings.Cut(v, "=")
		l.SecretVariables[variable], _, _ = strings.Cut(rest, "=")
	}
	l.Entrypoint = slices.Clone(l.Entrypoint[end+1:])
	l.Volumes = slices.Delete(slices.Clone(l.Volumes), at, at+1)
}

func (d *DockerEngine) ImageCommand(ctx context.Context, image string) (ImageCommand, error) {
	data, err := d.cli.ImageInspect(ctx, image)
	if err != nil {
		return ImageCommand{}, err
	}
	out := ImageCommand{OS: data.Os, Arch: data.Architecture}
	if c := data.Config; c != nil {
		out.Entrypoint, out.Cmd = c.Entrypoint, c.Cmd
	}
	return out, nil
}

func (p *PodmanEngine) ImageCommand(ctx context.Context, image string) (ImageCommand, error) {
	data, err := images.GetImage(p.operationContext(ctx), image, nil)
	if err != nil {
		return ImageCommand{}, err
	}
	if data == nil || data.ImageData == nil {
		return ImageCommand{}, errors.New("the engine did not describe the image")
	}
	out := ImageCommand{OS: data.Os, Arch: data.Architecture}
	if c := data.Config; c != nil {
		out.Entrypoint, out.Cmd = c.Entrypoint, c.Cmd
	}
	return out, nil
}
