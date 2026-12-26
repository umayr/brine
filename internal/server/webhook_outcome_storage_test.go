package server

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

func TestReceivedOutcomeSurvivesTerminalJournalFailure(t *testing.T) {
	t.Parallel()
	s, fs, _, _ := dispatcherServer(t)
	stack, err := fs.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	observer, err := s.newWebhookObservation(context.Background(), stack.PklPath, "deploy", false)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, observer.Started())
	s.webhooks.Close()
	observer.Finished(nil)
	if observer.result.Status != "unknown" || observer.result.Outcome != "success" || observer.result.Reason != "operation_history_unavailable" {
		t.Fatal("received fact overwritten", observer.result)
	}
}
