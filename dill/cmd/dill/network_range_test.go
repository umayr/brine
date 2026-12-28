package main

import (
	"errors"
	"strings"
	"testing"
)

func TestAnUnusableNetworkRangeIsAUsageError(t *testing.T) {
	for _, args := range [][]string{
		{"--network-range", "8.8.0.0/16", "status"},
		{"status", "--network-range", "10.0.0.0/30"},
	} {
		err := run(args)
		var usage usageError
		if !errors.As(err, &usage) || !strings.Contains(err.Error(), "not a private IPv4 range from /8 to /24") {
			t.Error(args, err)
		}
	}
}
