//go:build unix

package dill

import "context"

// StrictController retains the retired strict-secret controller interface.
type StrictController struct {
	Secret     *SecretRunner
	Resolve    func(string) (string, error)
	LegacyGate func(context.Context, string) error
}

func (c *StrictController) Up(ctx context.Context, path string) error {
	return ErrSecretUnavailable
}

func (c *StrictController) Plan(ctx context.Context, path string) (*PlanResult, error) {
	return nil, ErrSecretUnavailable
}

func (c *StrictController) Start(ctx context.Context, path string, restart bool) error {
	return ErrSecretUnavailable
}
