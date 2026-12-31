package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/imagelock"
)

// runLock reserves the output before reading the previous lock, so concurrent
// updates cannot overwrite one another. A leftover reservation requires manual
// inspection and removal; it is never assumed to belong to a dead process.
func runLock(ctx context.Context, opts commandOptions, args []string) error {
	flags := flag.NewFlagSet("lock", flag.ContinueOnError)
	addConfigFileFlag(flags, &opts)
	alias := ""
	flags.Func("file", "configuration file (alias for -f)", func(v string) error { alias = v; return nil })
	update := flags.String("update", "", "service or job to refresh")
	if err := flags.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if flags.NArg() != 0 {
		return usageError{fmt.Sprintf("unexpected arguments: %v", flags.Args())}
	}
	file := opts.ConfigFile
	if alias != "" {
		if opts.ConfigFileSet && filepath.Clean(opts.ConfigFile) != filepath.Clean(alias) {
			return usageError{fmt.Sprintf("-f %q and --file %q name different files", opts.ConfigFile, alias)}
		}
		file = alias
	}
	cfg, err := config.LoadForImageLock(ctx, file)
	if err != nil {
		return err
	}
	services, jobs := config.ImageReferences(cfg)
	var selectedServices, selectedJobs map[string]bool
	if *update != "" {
		selectedServices, selectedJobs = map[string]bool{}, map[string]bool{}
		_, service := services[*update]
		_, job := jobs[*update]
		if !service && !job {
			return usageError{fmt.Sprintf("unknown service or job %q", *update)}
		}
		if service {
			selectedServices[*update] = true
		}
		if job {
			selectedJobs[*update] = true
		}
	}
	path := filepath.Join(filepath.Dir(file), "dill.lock")
	if opts.DryRun { // nothing is written, so no other writer has to wait
		if _, err := buildLock(ctx, path, services, jobs, selectedServices, selectedJobs); err != nil {
			return err
		}
		_, err := fmt.Printf("would write %s\n", path)
		return err
	}
	reservation := path + ".reservation"
	f, err := os.OpenFile(reservation, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("lock reservation %s exists (another writer or stale reservation); inspect it before removal", reservation)
		}
		return err
	}
	defer os.Remove(reservation)
	if err := f.Close(); err != nil {
		return err
	}
	lock, err := buildLock(ctx, path, services, jobs, selectedServices, selectedJobs)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dill.lock-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// buildLock pins the images, keeping what the lock at path has for those that
// are not selected.
func buildLock(ctx context.Context, path string, services, jobs map[string]string, selectedServices, selectedJobs map[string]bool) (*imagelock.Lock, error) {
	previous, err := config.ReadImageLock(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return imagelock.Build(ctx, services, jobs, previous, selectedServices, selectedJobs, nil)
}
