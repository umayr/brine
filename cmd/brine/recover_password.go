package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/auth"
)

func resetOwnerPassword(flags *flag.FlagSet, dir, override string, input *os.File) error {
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
	info, err := input.Stat()
	if err != nil || !(info.Mode()&os.ModeNamedPipe != 0 || info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0) {
		return errors.New("provide the new password through a pipe or an owner-only regular file on stdin")
	}
	raw, err := io.ReadAll(io.LimitReader(input, 1027))
	if err != nil || len(raw) > 1026 {
		return auth.ErrCredentialInput
	}
	if bytes.HasSuffix(raw, []byte("\r\n")) {
		raw = raw[:len(raw)-2]
	} else {
		raw = bytes.TrimSuffix(raw, []byte("\n"))
	}
	if bytes.ContainsAny(raw, "\r\n") {
		return auth.ErrCredentialInput
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return auth.ErrCredentialInput
	}
	// Offline: a running Brine caches the old password and sessions.
	instance, err := lockInstance(dir, false)
	if err != nil {
		return err
	}
	defer instance.Close()
	return auth.ResetStoredOwnerPassword(dir, string(raw))
}
