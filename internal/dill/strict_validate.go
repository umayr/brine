//go:build unix

package dill

import "context"

// Validate rejects the retired strict-secret workflow.
func (c *StrictController) Validate(ctx context.Context, path string, content *string) error {
	return ErrSecretUnavailable
}
