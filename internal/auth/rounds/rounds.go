// Package rounds says how often a password is hashed. It is a package of its own
// so that tests elsewhere can lower the number: with that of a release, most of
// the time such tests take would go into hashing.
package rounds

// Password is what is advised today. Only tests change it.
var Password = 600_000

// Few lowers it. Call it in a TestMain, before anything is hashed.
func Few() { Password = 200 }
