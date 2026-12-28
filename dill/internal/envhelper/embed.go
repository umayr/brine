//go:build embedhelper

package envhelper

import _ "embed"

//go:embed helper-linux-amd64
var amd64 []byte

//go:embed helper-linux-arm64
var arm64 []byte

func init() { binaries["amd64"], binaries["arm64"] = amd64, arm64 }
