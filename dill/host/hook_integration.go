//go:build integration

package host

// InjectApplyHook makes Apply call f at its named points: evaluated, locked,
// gated, started, kept, shipped, finishing and, inside the section that lists
// resources, build. It exists only in builds for the integration tests, so that a test
// can change the world, or panic, at an exact step.
func InjectApplyHook(f func(point string)) { applyHook = f }
