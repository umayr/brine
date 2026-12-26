package config

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
)

var ErrBackupSettings = errors.New("backups need authentication; --backup-dir is an absolute private directory, --backup-keep at least 1 and --backup-interval 0 (manual only) or at least 1m")

// BackupFolder is where snapshots go: --backup-dir, or backups in the data
// folder.
func (c *Config) BackupFolder() string {
	if c.BackupDir != "" {
		return c.BackupDir
	}
	return filepath.Join(c.DataDir, "backups")
}

func (c *Config) validateBackup() error {
	keep := c.BackupKeep != 0 || c.Given["backup-keep"]
	if c.NoAuth && (c.BackupDir != "" || keep || c.BackupInterval != 0) {
		return ErrBackupSettings
	}
	if dir := c.BackupDir; dir != "" && (!filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, "\x00\r\n")) {
		return ErrBackupSettings
	}
	if keep && c.BackupKeep < 1 || c.BackupInterval != 0 && c.BackupInterval < time.Minute {
		return ErrBackupSettings
	}
	return nil
}
