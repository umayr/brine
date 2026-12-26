package main

import (
	"context"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/settingsfile"
)

// loadSettings reads the settings file, if one is named, and gives cfg the
// options it has that the command line, whose flags are given, does not.
func loadSettings(cfg *config.Config, given map[string]bool) (*settingsfile.File, error) {
	if cfg.SettingsFile == "" {
		return &settingsfile.File{}, nil
	}
	ctx := context.Background()
	pkl, _, err := host.FindPkl(ctx, "", pklFolder(cfg.DataDir))
	if err != nil {
		return nil, fmt.Errorf("the settings file cannot be read without Pkl: %w", err)
	}
	f, err := settingsfile.Load(ctx, pkl, cfg.SettingsFile)
	if err != nil {
		return nil, err
	}
	fileOptions(cfg, f, given)
	return f, nil
}

// fileOptions gives cfg the settings of f that are command-line options. One on
// the command line wins, which f.Options then says.
func fileOptions(cfg *config.Config, f *settingsfile.File, given map[string]bool) {
	f.Options = map[string]bool{}
	var every *time.Duration
	if f.Backup.Every != nil {
		d := f.Backup.Every.Duration()
		every = &d
	}
	option(f, given, "metrics", f.Metrics, &cfg.Metrics)
	option(f, given, "webhooks-enabled", f.Webhooks, &cfg.WebhooksEnabled)
	option(f, given, "console", f.Console, &cfg.Console)
	option(f, given, "backup-dir", f.Backup.Folder, &cfg.BackupDir)
	option(f, given, "backup-interval", every, &cfg.BackupInterval)
	option(f, given, "backup-keep", f.Backup.Keep, &cfg.BackupKeep)
	option(f, given, "metrics-history-enabled", f.MetricsHistory.Enabled, &cfg.MetricsHistoryEnabled)
	option(f, given, "public-url", f.SignIn.PublicURL, &cfg.OIDC.PublicURL)
	option(f, given, "oidc-issuer", f.SignIn.Issuer, &cfg.OIDC.Issuer)
	option(f, given, "oidc-client-id", f.SignIn.ClientID, &cfg.OIDC.ClientID)
	option(f, given, "oidc-client-secret-file", f.SignIn.ClientSecretFile, &cfg.OIDC.ClientSecretFile)
	option(f, given, "oidc-owner-group", f.SignIn.OwnerGroup, &cfg.OIDC.OwnerGroup)
	option(f, given, "oidc-deployer-group", f.SignIn.DeployerGroup, &cfg.OIDC.DeployerGroup)
	option(f, given, "oidc-viewer-group", f.SignIn.ViewerGroup, &cfg.OIDC.ViewerGroup)
	option(f, given, "oidc-groups-claim", f.SignIn.GroupsClaim, &cfg.OIDC.GroupsClaim)
}

func option[T any](f *settingsfile.File, given map[string]bool, name string, file, to *T) {
	if file == nil {
		return
	}
	if f.Options["--"+name] = given[name]; !given[name] {
		*to = *file
	}
}
