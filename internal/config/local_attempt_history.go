package config

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
)

func (c *Config) validateLocalAttemptHistory() error {
	dir := c.LocalAttemptHistoryDir
	if dir == "" {
		return nil
	}
	if runtime.GOOS != "linux" || c.NoAuth || c.Engine != "docker" || !filepath.IsAbs(dir) || dir == "/" || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\x00\r\n") {
		return errors.New("local attempt history requires authenticated Linux Docker and an absolute private directory")
	}
	for _, other := range []string{c.DataDir, c.SourceHistoryDir, c.SourceHistoryKey, c.RemoteRegistryDir, c.RemoteForwardDir, c.RemoteRevealSeedPath, c.RemoteRevealAuditDir, c.RemoteDeployCredentials, c.StagingSocket, c.MetricsHistoryDir, c.WebhooksDir, c.WebhooksKeyFile, c.BrokerPolicy} {
		if other == "" {
			continue
		}
		other, err := filepath.Abs(other)
		if err != nil || other == "/" || dir == other || strings.HasPrefix(dir, other+"/") || strings.HasPrefix(other, dir+"/") {
			return errors.New("local attempt history requires a directory separate from Brine data and other configured state")
		}
	}
	return nil
}
