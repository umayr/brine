//go:build !linux

package localattempts

import "time"

// Store remains unavailable on platforms without the qualified private journal.
type Store struct{}

func Initialize(string) error                                             { return ErrUnavailable }
func Open(string) (*Store, error)                                         { return nil, ErrUnavailable }
func (*Store) Close() error                                               { return ErrUnavailable }
func (*Store) Begin(Input, time.Time) (string, error)                     { return "", ErrUnavailable }
func (*Store) Finish(string, State, time.Time) error                      { return ErrUnavailable }
func (*Store) FinishOperation(string, State, time.Time, *Operation) error { return ErrUnavailable }
func (*Store) List(string, time.Time) ([]Record, error)                   { return nil, ErrUnavailable }
func (*Store) ListAll() ([]Record, error)                                 { return nil, ErrUnavailable }
