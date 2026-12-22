package dill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const (
	imagesTimeout = 30 * time.Second
	imagesLimit   = 8 << 20
)

// ServiceImage is a service's image settings as the project evaluates them.
type ServiceImage struct {
	PullPolicy string `json:"pullPolicy"`
	Platform   string `json:"platform"`
}

// errImages says nothing of the project: an evaluation error can quote it.
var errImages = errors.New("the project's image settings could not be read")

// ServiceImages evaluates the project at pklPath for each service's pull policy
// and platform, which Dill's plan does not report and its packages do not
// expose. The evaluation is confined as Dill confines its own: to the project's
// folder, with the stack's variables as its whole environment.
// Temporary: remove it when Dill reports these settings in its plan.
func (r *Runner) ServiceImages(ctx context.Context, pklPath string) (map[string]ServiceImage, error) {
	if err := r.checkSource(pklPath); err != nil {
		return nil, err
	}
	if r.InProcess == nil || r.ResolveStack == nil {
		return nil, errNoHostPackage
	}
	stack, err := r.ResolveStack(pklPath)
	if err != nil || stack == "" {
		return nil, errImages
	}
	env := []string{} // never nil, which would inherit Brine's environment
	if r.Variables != nil {
		variables, err := r.Variables.Effective(stack)
		if err != nil {
			return nil, errImages
		}
		for name, value := range variables {
			env = append(env, name+"="+value)
		}
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(pklPath))
	if err != nil {
		return nil, errImages
	}
	path := filepath.Join(root, filepath.Base(pklPath))
	args := []string{"eval", "--settings", "pkl:settings", "--cache-dir", r.InProcess.PklCacheDir, "--root-dir", root, "--omit-project-settings"}
	if _, err := os.Lstat(filepath.Join(root, "PklProject")); err == nil {
		args = append(args, "--project-dir", root)
	} else {
		args = append(args, "--no-project")
	}
	ctx, cancel := context.WithTimeout(ctx, imagesTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.InProcess.PklPath, append(args, path)...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = root, env, time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errImages
	}
	if err := cmd.Start(); err != nil {
		return nil, errImages
	}
	var out bytes.Buffer
	_, readErr := out.ReadFrom(io.LimitReader(stdout, imagesLimit))
	if out.Len() >= imagesLimit {
		cancel()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || out.Len() >= imagesLimit {
		return nil, errImages
	}
	var evaluated struct {
		Config struct {
			Services map[string]ServiceImage `json:"services"`
		} `json:"config"`
	}
	if json.Unmarshal(out.Bytes(), &evaluated) != nil || evaluated.Config.Services == nil {
		return nil, errImages
	}
	return evaluated.Config.Services, nil
}
