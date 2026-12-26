package config

import (
	"testing"
	"time"
)

func TestWebhookSettingsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Config)
		valid  bool
	}{
		{"off", func(*Config) {}, true},
		{"a limit without the switch", func(c *Config) { c.WebhooksMaxPending = 5 }, true},
		{"a limit without sign-in", func(c *Config) { c.WebhooksMaxPending, c.NoAuth = 5, true }, false},
		{"one switch", func(c *Config) { c.WebhooksEnabled = true }, true},
		{"no auth", func(c *Config) { c.WebhooksEnabled, c.NoAuth = true, true }, false},
		{"retention", func(c *Config) { c.WebhooksEnabled, c.WebhooksRetention = true, time.Hour }, false},
		{"unsafe cidr", func(c *Config) {
			c.WebhooksEnabled, c.WebhooksAllowPrivateCIDRs = true, []string{"0.0.0.0/0"}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			c.DataDir = "/data"
			tc.change(c)
			if e := c.Validate(); (e == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, e)
			}
		})
	}
}
