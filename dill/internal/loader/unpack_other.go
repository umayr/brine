//go:build !unix

package loader

import (
	"context"
	"errors"
)

// No program for such a system holds a Pkl.
func unpack(context.Context, string, []byte, string) (string, error) {
	return "", errors.New("this program holds no Pkl for this system")
}
