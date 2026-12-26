// Package schema is Dill's schema: which versions of it a recipe may be written
// for, and what gives Pkl the one inside this program for each: a package cache,
// and a reader of the short names.
package schema

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Oldest is the oldest version of the schema that this one stands in for. Raise
// it when the schema changes in a way that is not an addition, and say so in the
// release notes.
const Oldest = "0.43.0"

const address = "package://pkg.ushd.ca/dill@"

// program is what the user upgrades, and release its version, which is empty in
// a build that has none.
var program, release = "Dill", ""

var releaseVersion = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)`)

// UseRelease says which program this is and its version, as git describe gives
// it. Call it once, at the start. A build after a release goes by that release;
// one without a version reads every recipe since Oldest.
func UseRelease(name, version string) {
	program, release = name, ""
	if m := releaseVersion.FindStringSubmatch(version); m != nil && !older(m[1], Oldest) {
		release = m[1]
	}
}

// Version is the version that new recipes are written for.
func Version() string {
	if release == "" {
		return Oldest
	}
	return release
}

// URI is the schema that new recipes amend.
func URI() string { return scheme + ":schema@" + Version() }

// whyUnreadable says why a recipe written for version cannot be read, or nothing.
func whyUnreadable(version string) string {
	switch {
	case older(version, Oldest):
		return fmt.Sprintf("Written for Dill %s. This one reads %s and later, which write recipes another way: change that to %s and rewrite the rest as the recipe reference shows.", short(version), short(Oldest), Version())
	case release != "" && older(release, version):
		return fmt.Sprintf("Written for Dill %s. This is %s: upgrade %s.", short(version), short(release), program)
	}
	return ""
}

// bundled is the version of the package that holds the schema itself. Nobody
// names it: any other could be named in one file and not in the next.
func bundled() string { return Version() + "-bundled" }

// standIn is the text of a module that is the bundled file with nothing changed.
// The schema's extends it, since a template can extend no module that amends
// another. The helpers are not open to be extended, and nothing extends them.
func standIn(file string) string {
	uri := address + bundled() + "#/" + file
	if file == modules["schema"] {
		return fmt.Sprintf("open module dill\nextends %q\n", uri)
	}
	return fmt.Sprintf("amends %q\n", uri)
}

func short(version string) string { return strings.TrimSuffix(version, ".0") }

// older reports whether version a is below b. Both are three numbers.
func older(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range x {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m < n
		}
	}
	return false
}
