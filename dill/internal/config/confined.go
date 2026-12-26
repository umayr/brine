package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	Pkl string // absolute path of the binary
	// Root is the project directory, with symlinks resolved. Nothing outside it
	// can be read or imported.
	Root string
	// Repository, when set, is a directory around Root, with symlinks resolved,
	// from which modules may be imported as well. Nothing else there can be read.
	Repository string
	Variables  map[string]string // the whole environment of the evaluation
	// Name is what diagnostics call the file being loaded, when it stands in for
	// another.
	Name string
	// BindBase, when set, is the directory relative bind sources resolve
	// against, in place of the loaded file's own directory.
	BindBase string
	// MemoryLimit, when set, is how many bytes the evaluation may use. Only
	// Linux keeps to it.
	MemoryLimit uint64

	// Output is what the evaluator last printed.
	Output []byte
}

// offline are the options of every Pkl that reads a recipe: it loads files, and
// of all else only Dill's schema, from this program. files is the pattern of the
// files it may read. The proxy, where nothing listens, is in case an address is
// ever reached anyway.
func offline(from schema.Source, files string) []string {
	modules, resources := "pkl:,repl:,file:,modulepath:,"+from.Modules+","+from.Packages, "env:,prop:,modulepath:,"+files+","+from.Packages
	return []string{"--cache-dir", from.Cache, from.Reader, "--http-proxy", "http://127.0.0.1:1",
		"--allowed-modules", modules, "--allowed-resources", resources}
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

func (c *Confined) eval(ctx context.Context, path string) (out []byte, err error) {
	c.Output, err = c.pkl(ctx, path, "eval")
	return c.Output, err
}

// Imports names the files that the recipe at path imports, directly or through
// others, relative to Root and with slashes. It evaluates nothing.
func (c *Confined) Imports(ctx context.Context, path string) ([]string, error) {
	out, err := c.pkl(ctx, path, "analyze", "imports", "-f", "json")
	if err != nil {
		return nil, err
	}
	var graph struct{ Imports map[string]json.RawMessage }
	if err := json.Unmarshal(out, &graph); err != nil || graph.Imports == nil {
		return nil, errors.New("pkl analyze: its answer cannot be read")
	}
	files := []string{}
	for module := range graph.Imports {
		at, err := url.Parse(module)
		if err != nil || at.Scheme != "file" || at.Path == path {
			continue
		}
		file, err := filepath.Rel(c.Root, at.Path)
		if err != nil {
			return nil, err
		}
		files = append(files, filepath.ToSlash(file))
	}
	slices.Sort(files)
	return files, nil
}

// pkl runs a command of Pkl's on the recipe at path and returns what it prints.
// A recipe it refuses is an *EvaluatorError.
func (c *Confined) pkl(ctx context.Context, path string, command ...string) ([]byte, error) {
	top, files := c.Root, "file:"
	if c.Repository != "" {
		top = c.Repository
		root := (&url.URL{Scheme: "file", Path: c.Root + "/"}).String()
		files = strings.ReplaceAll(regexp.QuoteMeta(root), ",", ".") // a comma ends a pattern
	}
	args := []string{"--settings", "pkl:settings", "--root-dir", top, "--omit-project-settings"}
	if project := c.project(filepath.Dir(path)); project != "" {
		args = append(args, "--project-dir", project)
	} else {
		args = append(args, "--no-project")
	}
	var stdout, stderr *limitedBuffer
	report, err := schema.Evaluate(path, command, func(from schema.Source, command []string) (string, error) {
		var cmd *exec.Cmd
		cmd, stdout, stderr = c.command(ctx, filepath.Dir(path), slices.Concat(command, offline(from, files), args, []string{path})...)
		err := c.run(cmd)
		return stderr.String(), err
	})
	if ctx.Err() != nil {
		return nil, fmt.Errorf("pkl: %w", ctx.Err())
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("pkl: %w", err)
		}
		if c.MemoryLimit > 0 && strings.Contains(report, "java.lang.OutOfMemoryError") {
			return nil, &EvaluatorError{Err: fmt.Errorf("evaluating it needs more than the %d MB of memory it may use", c.MemoryLimit>>20)}
		}
		if plain, ok := missingImage([]byte(report)); ok {
			return nil, &EvaluatorError{Err: errors.New(plain)}
		}
		file := c.Name
		if rel, err := filepath.Rel(c.Root, path); file == "" && err == nil {
			file = filepath.ToSlash(rel)
		}
		if missing, ok := missingSetting([]byte(report), path, file); ok {
			return nil, missing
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
	return stdout.Bytes(), nil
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
