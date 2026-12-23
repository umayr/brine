package core

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestRestoreThatRunsOutOfTimeSaysSo(t *testing.T) {
	one := config.GracePeriod(1)
	spec := restoreSpec
	spec.Timeout = &one
	run, engine, _ := restoreSetup(t, spec)
	engine.block = true
	var failure *SnapshotError
	if err := run.save(context.Background(), "db"); !errors.As(err, &failure) ||
		failure.Detail != "the restore ran past its time limit of 1s" {
		t.Fatal(err)
	}
}
