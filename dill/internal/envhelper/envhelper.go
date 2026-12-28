// Package envhelper holds the program that a container with secret variables
// starts through. It is built into a program that has the embedhelper tag, as
// `make build` and the releases do.
package envhelper

import (
	"errors"
	"fmt"
)

// binaries are the helpers by architecture, empty without the embedhelper tag.
var binaries = map[string][]byte{}

// Binary is the helper for an image of the architecture, as engines name it.
func Binary(arch string) ([]byte, error) {
	if arch != "amd64" && arch != "arm64" {
		return nil, fmt.Errorf("secret variables need an amd64 or arm64 image, not %q", arch)
	}
	if b := binaries[arch]; len(b) > 0 {
		return b, nil
	}
	return nil, errors.New("this build of Dill has no helper for secret variables: build it with make, or use a release")
}
