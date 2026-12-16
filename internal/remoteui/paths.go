package remoteui

// MutatingPaths lists every /remote path that accepts a state-changing (POST)
// request. The server's audit table must map each one, and
// TestEveryRemotePathIsClassified fails when a /remote path literal appears in
// this package that is in neither list, so a new route cannot skip auditing.
var MutatingPaths = []string{
	"/remote/pair",
	"/remote/forget",
	"/remote/session",
	"/remote/logs",
	"/remote/inspect",
	"/remote/enrollment/review",
	"/remote/enrollment/approve",
	"/remote/reveal/review",
	"/remote/reveal/approve",
	"/remote/deployment",
	"/remote/deployment/create",
	"/remote/deployment/stage",
	"/remote/deployment/prepare",
	"/remote/deployment/apply-prepared",
	"/remote/deployment/review",
	"/remote/deployment/recover",
	"/remote/deployment/git",
	"/remote/deployment/git-config",
	"/remote/deployment/remove-preview",
	"/remote/deployment/stop-preview",
}

// ReadOnlyPaths lists /remote paths that never change state (pages, reads) or
// are refused outright.
var ReadOnlyPaths = []string{
	"/remote",
	"/remote/",
	"/remote/inventory",
	"/remote/container-memory",
	"/remote/container-metrics",
	"/remote/enrollment",
	"/remote/enroll",
	"/remote/reveal",
	"/remote/reveal/",
	"/remote/review",
}
