package config

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
)

var ErrBackupSettings = errors.New("backups require authentication, an absolute private directory and --backup-keep of at least 1; --backup-interval is 0 (manual only) or at least 1m")

func (c *Config) validateBackup() error {
	if c.BackupDir == "" {
		if c.BackupInterval != 0 || c.BackupKeep != 0 {
			return ErrBackupSettings
		}
		return nil
	}
	dir := c.BackupDir
	if c.NoAuth || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, "\x00\r\n") ||
		c.BackupKeep < 1 || (c.BackupInterval != 0 && c.BackupInterval < time.Minute) {
		return ErrBackupSettings
	}
	return nil
}
