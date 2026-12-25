//go:build embedpkl

package loader

import _ "embed"

//go:embed pkl-linux-arm64.gz
var packed []byte

func init() { own = packed }
