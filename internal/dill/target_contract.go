package dill

import "github.com/umayr/brine/internal/target"

// TargetIdentity is configuration only, not negotiated engine identity/readiness.
func (r *Runner) TargetIdentity() target.Identity {
	return target.Configured(r.Engine, r.Socket)
}
