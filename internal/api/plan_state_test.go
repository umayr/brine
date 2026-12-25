package api

import (
	"encoding/json"
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestAPIStackMetadataOmitsPrivateLineage(t *testing.T) {
	st := &store.Stack{Name: "demo", Entrypoint: "compose.pkl", SourceHistory: json.RawMessage(`{"identity":"private"}`)}
	if stackReadMetadata(st).SourceHistory != nil || st.SourceHistory == nil {
		t.Fatal("history exposed or stored metadata modified")
	}
}
