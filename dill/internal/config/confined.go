package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/schema"
)

const (
	confinedOutputLimit     = 8 << 20
	confinedDiagnosticLimit = 64 << 10
)

// Confined evaluates a project for a long-lived caller. Everything Pkl is given
// is a field: nothing comes from the process environment, the user's Pkl
// settings or the working directory.
type Confined struct {
	Pkl      string // absolute path of the binary
	CacheDir string // of every package but Dill's schema
	// Root is the project directory, with symlinks resolved. Nothing outside it
	// can be read or imported.
	Root      string
	Variables map[string]string // the whole environment of the evaluation
	// Name is what diagnostics call the file being loaded, when it stands in for
	// another.
	Name string
	// BindBase, when set, is the directory relative bind sources resolve
	// against, in place of the loaded file's own directory.
	BindBase string
	// NoNetwork keeps the evaluation off the network: it may not load or read an
	// https: address, which is also how Pkl downloads a package it does not have
	// yet. Packages already in CacheDir still load.
	NoNetwork bool
	// MemoryLimit, when set, is how many bytes the evaluation may use. Only
	// Linux keeps to it.
	MemoryLimit uint64

	// Output is what the evaluator last printed.
	Output []byte
}

// evalCommand starts a pkl eval with what every evaluation is given: the cache
// and packages that schema.Evaluate says, and otherwise Pkl's own allowlists.
func evalCommand(cache, packages string) []string {
	return []string{"eval", "--cache-dir", cache,
		"--allowed-modules", "pkl:,repl:,file:,modulepath:,https:," + packages,
		"--allowed-resources", "env:,prop:,modulepath:,file:,https:," + packages}
}

// Without the network there is no https:, and a proxy where nothing listens in
// case one is ever reached anyway.
func noNetwork(command []string) []string {
	for i := range command {
		command[i] = strings.Replace(command[i], ",https:,", ",", 1)
	}
	return append(command, "--http-proxy", "http://127.0.0.1:1")
}

// Load is the package's Load, evaluating as c says. The path must be inside
// c.Root.
func (c *Confined) Load(ctx context.Context, path string) (*DillConfig, error) {
	return load(ctx, path, evaluation{confined: c, lock: true})
}

// limitedBuffer keeps the first limit bytes and notes that there were more.
type limitedBuffer struct {
	bytes.Buffer
	limit int
	over  bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.limit - b.Len(); n > room {
		p, b.over = p[:room], true
	}
	b.Buffer.Write(p)
	return n, nil
}

// project returns the directory of the PklProject that governs dir, looking no
// higher than the root.
func (c *Confined) project(dir string) string {
	for {
		if _, err := os.Lstat(filepath.Join(dir, "PklProject")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if dir == c.Root || parent == dir {
			return ""
		}
		dir = parent
	}
}

func (c *Confined) command(ctx context.Context, dir string, args ...string) (*exec.Cmd, *limitedBuffer, *limitedBuffer) {
	cmd := exec.CommandContext(ctx, c.Pkl, args...)
	cmd.Dir = dir
	// Never nil: that would inherit this process's environment.
	cmd.Env = make([]string, 0, len(c.Variables))
	for name, value := range c.Variables {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	sort.Strings(cmd.Env)
	cmd.WaitDelay = time.Second
	stdout := &limitedBuffer{limit: confinedOutputLimit}
	stderr := &limitedBuffer{limit: confinedDiagnosticLimit}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

// run runs an evaluation within its memory limit, or not at all.
func (c *Confined) run(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	var limited error
	if c.MemoryLimit > 0 {
		if limited = limitMemory(cmd.Process.Pid, c.MemoryLimit); limited != nil {
			_ = cmd.Process.Kill()
		}
	}
	err := cmd.Wait()
	if limited != nil && err != nil {
		return fmt.Errorf("limit its memory: %w", limited)
	}
	return err
}

func (c *Confined) eval(ctx context.Context, path string) ([]byte, error) {
	args := []string{"--settings", "pkl:settings", "--root-dir", c.Root, "--omit-project-settings"}
	if project := c.project(filepath.Dir(path)); project != "" {
		args = append(args, "--project-dir", project)
	} else {
		args = append(args, "--no-project")
	}
	var stdout, stderr *limitedBuffer
	report, err := schema.Evaluate(c.CacheDir, path, func(cache, packages string) (string, error) {
		command := evalCommand(cache, packages)
		if c.NoNetwork {
			command = noNetwork(command)
		}
		var cmd *exec.Cmd
		cmd, stdout, stderr = c.command(ctx, filepath.Dir(path), slices.Concat(command, args, []string{path})...)
		err := c.run(cmd)
		return stderr.String(), err
	})
	if ctx.Err() != nil {
		return nil, fmt.Errorf("pkl eval: %w", ctx.Err())
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("pkl eval: %w", err)
		}
		if c.MemoryLimit > 0 && strings.Contains(report, "java.lang.OutOfMemoryError") {
			return nil, &EvaluatorError{Err: fmt.Errorf("evaluating it needs more than the %d MB of memory it may use", c.MemoryLimit>>20)}
		}
		if plain, ok := missingImage([]byte(report)); ok {
			return nil, &EvaluatorError{Err: errors.New(plain)}
		}
		values := KnownValues(c.Variables, nil)
		message := plainReport(report)
		diagnostics := ParsePklDiagnostics([]byte(message), c.Root, values...)
		message = Redact(message, values)
		if c.Name != "" {
			loaded, relErr := filepath.Rel(c.Root, path)
			for i := range diagnostics {
				if relErr == nil && diagnostics[i].File == filepath.ToSlash(loaded) {
					diagnostics[i].File = c.Name
				}
			}
			// Pkl also names a module without its extension.
			stem := func(p string) string { return strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)) }
			message = strings.ReplaceAll(message, stem(path), stem(c.Name))
		}
		return nil, &EvaluatorError{Err: errors.New(message), Diagnostics: diagnostics}
	}
	if stdout.over {
		return nil, &InvalidError{Err: errors.New("evaluated configuration is too large")}
	}
	c.Output = stdout.Bytes()
	return c.Output, nil
}

// ErrFormatSyntax is wrapped by the Format error for text Pkl cannot parse.
var ErrFormatSyntax = errors.New("pkl cannot format this text")

// Format returns text formatted as Pkl source. Only c.Pkl and c.Variables are
// used.
func (c *Confined) Format(ctx context.Context, text string) (string, error) {
	cmd, stdout, stderr := c.command(ctx, string(filepath.Separator), "format", "-")
	cmd.Stdin = strings.NewReader(text)
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("pkl format: %w", ctx.Err())
	}
	var exit *exec.ExitError
	switch {
	// Pkl exits 11 when the text was not already formatted.
	case err == nil, errors.As(err, &exit) && exit.ExitCode() == 11:
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return "", fmt.Errorf("%w: %s", ErrFormatSyntax, stderr.String())
	default:
		return "", fmt.Errorf("pkl format: %w", err)
	}
	if stdout.over {
		return "", errors.New("pkl format: output is too large")
	}
	return stdout.String(), nil
}
