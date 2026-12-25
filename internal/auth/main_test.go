package auth

import (
	"os"
	"testing"

	"github.com/umayr/brine/internal/auth/rounds"
)

func TestMain(m *testing.M) {
	rounds.Few()
	os.Exit(m.Run())
}
