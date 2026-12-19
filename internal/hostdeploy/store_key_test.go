package hostdeploy

import "testing"

// A request without a recipe, such as a stop by labels, can be the first record
// of a store. Deploying afterwards still works: the key requests are checked
// with was made before that record, not left to the first deploy.
func TestFirstRecordWithoutARecipeLeavesTheStoreUsable(t *testing.T) {
	s := NewStore(t.TempDir())
	id, err := NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(&Record{RequestID: id, Stack: "g", Host: LocalHost, Action: ActionStop, Fallback: FallbackSource}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Digest(map[string]string{"A": "1"}); err != nil {
		t.Fatalf("a deploy after a stop by labels: %v", err)
	}
}
