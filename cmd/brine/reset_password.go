package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
)

// onlyFlags reports whether --data-dir was given, and beside it nothing but the
// flags named.
func onlyFlags(flags *flag.FlagSet, names ...string) bool {
	dir, other := false, false
	flags.Visit(func(f *flag.Flag) {
		dir = dir || f.Name == "data-dir"
		other = other || (f.Name != "data-dir" && !slices.Contains(names, f.Name))
	})
	return dir && !other && flags.NArg() == 0
}

func resetOwnerPassword(flags *flag.FlagSet, dir, override string, out io.Writer) error {
	// Require a dedicated invocation to avoid resetting the wrong installation or
	// executing one action when the operator intended a different provisioning mode.
	if !onlyFlags(flags, "reset-owner-password") || override != "" {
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

// resetSecondFactor is the way back in when every factor is lost. Whoever can
// run it can already read and change the data folder.
func resetSecondFactor(flags *flag.FlagSet, cfg *config.Config, out io.Writer) error {
	if !onlyFlags(flags, "reset-second-factor", "audit-dir") {
		return errors.New("this needs --reset-second-factor and --data-dir, and takes only --audit-dir beside them")
	}
	dir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return err
	}
	cfg.DataDir = dir
	// Offline: a running Brine holds the factors.
	instance, err := lockInstance(dir, false)
	if err != nil {
		return err
	}
	defer instance.Close()
	found, required, err := auth.RemoveStoredFactors(dir)
	if err != nil {
		return fmt.Errorf("nothing was removed: %w", err)
	}
	if !found {
		fmt.Fprintln(out, "There is no second factor to remove.")
		return nil
	}
	fmt.Fprintln(out, "The second factors and recovery codes were removed. The password is unchanged.")
	if required {
		fmt.Fprintln(out, "The local login must have a factor: the next sign-in opens only the page that adds one.")
	}
	trail := audit.Open(cfg.EffectiveAuditDir(), 0)
	trail.Record(audit.Entry{Time: time.Now(), Actor: "command on the host", Via: "none", Action: "second-factor.reset", Result: audit.ResultAccepted})
	if status := trail.Status(); status.State != audit.StateOK || status.WriteFailed || status.Dropped > 0 {
		fmt.Fprintf(out, "This could not be written to the audit log %s.\n", trail.Path())
		return nil
	}
	fmt.Fprintf(out, "This is in the audit log %s.\n", trail.Path())
	return nil
}
