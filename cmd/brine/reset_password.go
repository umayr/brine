package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
)

func resetOwnerPassword(flags *flag.FlagSet, dir, override string, out io.Writer) error {
	// Require a dedicated invocation to avoid resetting the wrong installation or
	// executing one action when the operator intended a different provisioning mode.
	explicitDir, other := false, false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "data-dir":
			explicitDir = true
		case "reset-owner-password":
		default:
			other = true
		}
	})
	if !explicitDir || other || flags.NArg() != 0 || override != "" {
		return errors.New("reset requires only --reset-owner-password and --data-dir; deployment-managed passwords must be changed at their source")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return auth.ErrCredentialInput
	}
	// Offline: a running Brine caches the old password and sessions.
	instance, err := lockInstance(dir, false)
	if err != nil {
		return err
	}
	defer instance.Close()
	user, password, err := auth.ResetStoredOwnerPassword(dir)
	if password != "" {
		fmt.Fprintf(out, "New password for %s, shown once:\n  %s\nStart Brine, sign in and change it in Settings. Any metrics key was revoked.\n", user, password)
	}
	return err
}
