//go:build !linux

package config

// limitMemory does nothing here: only Linux can bound another program's memory.
func limitMemory(int, uint64) error { return nil }
