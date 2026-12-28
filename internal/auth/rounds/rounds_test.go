package rounds

import "testing"

func TestPasswordsAreHashedAsAdvised(t *testing.T) {
	if Password < 600_000 {
		t.Fatalf("a password is hashed with %d rounds", Password)
	}
}
