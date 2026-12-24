package config

import "golang.org/x/sys/unix"

// limitMemory bounds the private memory of a program that has just started.
// Pkl's native binary takes no heap option, so the kernel is asked to.
func limitMemory(pid int, bytes uint64) error {
	return unix.Prlimit(pid, unix.RLIMIT_DATA, &unix.Rlimit{Cur: bytes, Max: bytes}, nil)
}
