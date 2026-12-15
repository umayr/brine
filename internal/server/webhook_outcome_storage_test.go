package server

import (
	"context"
	"testing"
)

func TestReceivedOutcomeSurvivesTerminalJournalFailure(t *testing.T) {
	s, fs, _, _ := dispatcherServer(t)
	stack, err := fs.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	observer, err := s.newWebhookObservation(context.Background(), stack.PklPath, "deploy", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = observer.Started(); err != nil {
		t.Fatal(err)
	}
	s.webhooks.Close()
	observer.Finished(nil)
	if observer.result.Status != "unknown" || observer.result.Outcome != "success" || observer.result.Reason != "operation_history_unavailable" {
		t.Fatal("received fact overwritten", observer.result)
	}
}
