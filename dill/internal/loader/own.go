package loader

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// own is the pinned Pkl, gzipped, in a program built with the embedpkl tag, as
// the released ones are. It is nil in every other program.
var own []byte

//go:embed licenses
var licenses embed.FS

// Licenses is the licence and notice texts that come with Pkl.
func Licenses() string {
	var out strings.Builder
	out.WriteString("Pkl " + PklVersion + " (https://pkl-lang.org), which this program runs and may hold:\n")
	files, _ := fs.Glob(licenses, "licenses/*.txt")
	for _, name := range files {
		text, _ := licenses.ReadFile(name)
		out.WriteString("\n==> " + filepath.Base(name) + " <==\n\n" + string(text))
	}
	return out.String()
}

// Find is the Pkl of a program that keeps running: name if given, else
// DILL_PKL_PATH, else its own, unpacked below dir, and in a program without
// one, pkl in PATH. Nothing is downloaded.
func Find(ctx context.Context, name, dir string) (string, error) {
	if name == "" {
		name = os.Getenv("DILL_PKL_PATH")
	}
	if name == "" && own != nil {
		return unpack(ctx, dir, own, pinnedSum())
	}
	if name == "" {
		name = "pkl"
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("there is no pkl program (set DILL_PKL_PATH, or put pkl in PATH): %w", err)
	}
	return filepath.Abs(path)
}

// Version runs the pkl at path for the version it says it is.
func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out []byte
	var err error
	// A file that was just written can be busy for a moment, while a process
	// that another goroutine is starting still has it open.
	for range 20 {
		if out, err = exec.CommandContext(ctx, path, "--version").Output(); !errors.Is(err, syscall.ETXTBSY) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	// Without the loader it was built for, the system says only that there is
	// no such file.
	why := "Pkl needs glibc, which Alpine and other musl systems lack: use the Brine image there, or set DILL_PKL_PATH to a pkl that runs"
	if errors.Is(err, fs.ErrPermission) {
		why = "The folder " + filepath.Dir(path) + " may not allow programs to run (noexec): set DILL_PKL_PATH to a pkl somewhere else"
	}
	return "", fmt.Errorf("%s does not run (%w). %s", path, err, why)
}

// About names the Pkl a program uses and where it is, and writes nothing. dir is
// where its own would be unpacked.
func About(ctx context.Context, dir string) string {
	if os.Getenv("DILL_PKL_PATH") == "" && own != nil {
		return "Pkl " + PklVersion + ", inside this program; runs from " + filepath.Join(dir, PklVersion, "pkl")
	}
	path, err := Find(ctx, "", dir)
	if err != nil {
		return err.Error()
	}
	version, err := Version(ctx, path)
	if err != nil {
		return err.Error()
	}
	return version + " at " + path
}
