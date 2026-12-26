// Package dill holds Dill's schema.
package dill

import "embed"

// Schema is the modules of the schema package, as this source tree has them.
//
//go:embed *.pkl
var Schema embed.FS
