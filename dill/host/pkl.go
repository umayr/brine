package host

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/loader"
)

// FindPkl is the Pkl program for a long-lived caller, and the version it says it
// is. name is the program to use; "" looks in DILL_PKL_PATH, beside the calling
// program and in PATH. It runs what it finds. Nothing is downloaded.
func FindPkl(ctx context.Context, name string) (path, version string, err error) {
	if name == "" {
		if name = loader.Installed(); name == "" {
			return "", "", fmt.Errorf("there is no pkl program: the release archive holds one; put it beside this program or in PATH, or set DILL_PKL_PATH")
		}
	}
	if path, err = exec.LookPath(name); err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", "", fmt.Errorf("pkl: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		// Without the loader it was built for, the system says only that there
		// is no such file.
		return "", "", fmt.Errorf("%s does not run (%w). Pkl needs glibc: on Alpine and other systems without it, use the Brine image", path, err)
	}
	return path, strings.TrimSpace(string(out)), nil
}
