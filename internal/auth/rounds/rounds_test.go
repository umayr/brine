package rounds

import "testing"

func TestPasswordsAreHashedAsAdvised(t *testing.T) {
	if Password < 600_000 || OldPassword != 210_000 {
		t.Fatalf("a password is hashed with %d rounds, one from before 0.40 is read with %d", Password, OldPassword)
	}
}
