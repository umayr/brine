package agenthost

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

func TestAnAgentIsNotReplacedWhileItWorks(t *testing.T) {
	s := &Service{}
	release, ok := s.HoldWork()
	if !ok {
		t.Fatal("an idle agent is busy")
	}
	if s.startOperation("a", &operation{}) {
		t.Fatal("a deploy started during the upgrade")
	}
	release()
	if !s.startOperation("a", &operation{}) {
		t.Fatal("still held")
	}
	if _, ok := s.HoldWork(); ok {
		t.Fatal("held while deploying")
	}
	s.endOperation("a")
	done, _ := s.deploying.uploads.take(1)
	if _, ok := s.HoldWork(); ok {
		t.Fatal("held while uploading")
	}
	done()
	_, end, err := s.startMove(context.Background(), "stack", "move")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.HoldWork(); ok {
		t.Fatal("held while copying")
	}
	end()
}

func TestBrinesOwnAgentIsNotUpgraded(t *testing.T) {
	answer, err := (&Service{}).Upgrade(context.Background(), &agentapi.UpgradeRequest{Version: "v9.0.0"})
	if err != nil || answer.Code != agentapi.UpgradeCode_UPGRADE_CODE_OFF {
		t.Fatal(answer, err)
	}
}
