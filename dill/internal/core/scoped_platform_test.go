package core

import (
	"context"
	"testing"
)

func TestScopedPlatformValidation(t *testing.T) {
	var none context.Context
	if err := validateScopedPlatform(none, "linux"); err == nil {
		t.Fatal("nil context accepted")
	}
	if err := validateScopedPlatform(context.Background(), "windows"); err == nil {
		t.Fatal("Windows accepted")
	}
	if err := validateScopedPlatform(context.Background(), "linux"); err != nil {
		t.Fatal(err)
	}
	if err := validateScopedPlatform(context.Background(), "darwin"); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigWithVars(none, "unused", nil); err == nil {
		t.Fatal("nil context accepted by API")
	}
}
