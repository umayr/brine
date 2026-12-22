//go:build linux || darwin

package hosthelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxConfig  = 64 * 1024
	maxTimeout = 24 * time.Hour
)

type config struct {
	Socket    string             `json:"socket"`
	StateDir  string             `json:"state_dir"`
	SocketGID *int               `json:"socket_gid"`
	AllowUIDs []uint32           `json:"allow_uids"`
	Commands  map[string]command `json:"commands"`
}

type command struct {
	Path    string   `json:"path"`
	Args    []string `json:"args"`
	Timeout string   `json:"timeout"`
	Stacks  []string `json:"stacks"` // omitted allows every stack
	// StartsServices is the owner's word that what the script leaves outside its
	// process group is a service that is meant to keep running.
	StartsServices bool `json:"starts_services"`
	// AllowRemove is the owner's word that the script knows the remove
	// operation: one that ignores the operation's name would save instead.
	AllowRemove bool `json:"allow_remove"`

	timeout time.Duration
}

// denial says why a stack may not use the command for an operation, or nothing.
// It is for the owner's log only.
func (c command) denial(stack string, op Operation) string {
	switch {
	case c.Stacks != nil && !slices.Contains(c.Stacks, stack):
		return "the stack is not in its stacks list"
	// A service left running on restored data would be a second writer.
	case c.StartsServices && op == Restore:
		return "a script marked starts_services cannot restore"
	case c.StartsServices && op == Remove:
		return "a script marked starts_services cannot remove"
	case !c.AllowRemove && op == Remove:
		return "the script is not marked allow_remove"
	}
	return ""
}

// checkPath requires path and every parent directory to belong to root or to
// the helper's own user, to be writable by that owner only and to be no symlink.
// Parents above trust are not looked at; it is "/" outside tests.
func checkPath(path, trust string, dir bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%s: not a clean absolute path", path)
	}
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("%s: is a symlink", p)
		case !ok || st.Uid != 0 && int(st.Uid) != os.Geteuid():
			return fmt.Errorf("%s: owned by another user", p)
		case info.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("%s: writable by group or others", p)
		case p != path && !info.IsDir(), p == path && dir && !info.IsDir():
			return fmt.Errorf("%s: not a directory", p)
		case p == path && !dir && !info.Mode().IsRegular():
			return fmt.Errorf("%s: not a regular file", p)
		}
		if p == trust || p == filepath.Dir(p) {
			return nil
		}
	}
}

func checkScript(path, trust string) error {
	if err := checkPath(path, trust, false); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o100 == 0 {
		return fmt.Errorf("%s: not executable", path)
	}
	return nil
}

func loadConfig(path, trust string) (config, error) {
	var cfg config
	if err := checkPath(path, trust, false); err != nil {
		return cfg, fmt.Errorf("configuration: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, maxConfig))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("configuration: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return cfg, errors.New("configuration: unexpected data after the object")
	}
	if !filepath.IsAbs(cfg.Socket) || !filepath.IsAbs(cfg.StateDir) {
		return cfg, errors.New("configuration: socket and state_dir must be absolute paths")
	}
	// Chown reads -1 as "leave the group".
	if cfg.SocketGID != nil && *cfg.SocketGID < 0 {
		return cfg, errors.New("configuration: socket_gid must not be negative")
	}
	for name, c := range cfg.Commands {
		if !namePattern.MatchString(name) {
			return cfg, fmt.Errorf("configuration: invalid command name %q", name)
		}
		c.timeout, err = time.ParseDuration(c.Timeout)
		if err != nil || c.timeout <= 0 || c.timeout > maxTimeout {
			return cfg, fmt.Errorf("configuration: %s needs a timeout of at most %s", name, maxTimeout)
		}
		if c.Stacks != nil && len(c.Stacks) == 0 {
			return cfg, fmt.Errorf("configuration: %s has an empty stacks list; omit it to allow every stack", name)
		}
		for _, s := range c.Stacks {
			if !stackPattern.MatchString(s) {
				return cfg, fmt.Errorf("configuration: %s lists an invalid stack %q", name, s)
			}
		}
		for _, a := range c.Args {
			if strings.ContainsRune(a, 0) {
				return cfg, fmt.Errorf("configuration: %s has an argument with a NUL byte", name)
			}
		}
		if err := checkScript(c.Path, trust); err != nil {
			return cfg, fmt.Errorf("configuration: %s: %w", name, err)
		}
		cfg.Commands[name] = c
	}
	return cfg, nil
}
