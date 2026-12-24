// Package docs holds the documents that Brine itself shows.
package docs

import _ "embed"

// Agents is the guide for a coding agent that proposes changes.
//
//go:embed agents.md
var Agents string
