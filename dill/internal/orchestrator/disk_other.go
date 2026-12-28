//go:build !unix

package orchestrator

func freeSpace(string) (uint64, bool) { return 0, false }
