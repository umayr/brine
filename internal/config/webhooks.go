package config

import (
	"errors"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/webhooks"
)

var ErrWebhookSettings = errors.New("webhooks need authentication; check the --webhooks-* limits")

// WebhooksDir holds the webhook database and its key. Brine makes it.
func (c *Config) WebhooksDir() string { return filepath.Join(c.DataDir, "webhooks") }

func (c *Config) validateWebhooks() error {
	tuned := len(c.WebhooksAllowPrivateCIDRs) > 0 || c.WebhooksMaxPending != 0 || c.WebhooksRetention != 0
	if c.NoAuth && (c.WebhooksEnabled || tuned) || c.WebhooksMaxPending < 0 || c.WebhooksMaxPending > 100000 {
		return ErrWebhookSettings
	}
	if c.WebhooksRetention != 0 && (c.WebhooksRetention < 24*time.Hour || c.WebhooksRetention > 90*24*time.Hour) {
		return ErrWebhookSettings
	}
	client, e := webhooks.NewDeliveryClient(c.WebhooksAllowPrivateCIDRs)
	if e != nil {
		return ErrWebhookSettings
	}
	client.CloseIdleConnections()
	return nil
}
