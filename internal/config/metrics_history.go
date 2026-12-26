package config

import (
	"errors"
	"os"
	"path/filepath"
)

// MetricsHistoryFolder is the folder that holds the metrics history file. It is
// the data folder unless --metrics-history-dir names another, which must already
// exist.
func (c *Config) MetricsHistoryFolder() (string, error) {
	if c.MetricsHistoryMaxPages < 0 {
		return "", errors.New("--metrics-history-max-pages must be 0 (no limit) or more")
	}
	dir := c.MetricsHistoryDir
	if dir == "" {
		return c.DataDir, nil
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", errors.New("--metrics-history-dir must be an absolute, clean path")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", errors.New("--metrics-history-dir must be an existing folder")
	}
	return dir, nil
}
