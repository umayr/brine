package web

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
)

func TestDataProblemSaysThatAFileWasTooLarge(t *testing.T) {
	t.Parallel()
	got := dataProblem(context.Background(), "nas", hostdeploy.ErrFileTooLarge)
	if want := "nas sent more of this file than the limit allows, so it was not read."; got != want {
		t.Fatalf("got %q", got)
	}
}
