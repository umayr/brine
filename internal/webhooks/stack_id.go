package webhooks

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// StackID names a stack in a trigger: a stack of the same name made later has
// another one. It is empty for a stack without a name or a creation time.
func StackID(name string, created time.Time) string {
	if name == "" || created.IsZero() {
		return ""
	}
	sum := sha256.Sum256([]byte(name + "\x00" + created.UTC().Format(time.RFC3339Nano)))
	return "stack_" + hex.EncodeToString(sum[:])
}
