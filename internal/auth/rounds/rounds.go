// Package rounds says how often a password is hashed. It is a package of its own
// so that tests elsewhere can lower the numbers: with those of a release, most of
// the time such tests take would go into hashing.
package rounds

// Password is what is advised today. OldPassword is what Brine up to 0.39 used:
// credentials.json does not say which made its hash, as such a Brine refuses a
// field it does not know. Only Few changes them.
var (
	Password    = 600_000
	OldPassword = 210_000
)

// Few lowers both. Call it in a TestMain, before anything is hashed.
func Few() { Password, OldPassword = 200, 100 }
