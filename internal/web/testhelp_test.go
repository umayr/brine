package web

import (
	"testing"

	"github.com/umayr/brine/internal/store"
)

func testRecipes(t testing.TB) *store.FSRecipeStore {
	t.Helper()
	rs, err := store.NewFSRecipeStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return rs
}
