package web

import (
	"testing"

	"github.com/umayr/brine/internal/store"
)

func TestRecipeListCountSumsEveryCategory(t *testing.T) {
	t.Parallel()
	data := &recipeListData{ByCategory: map[string][]*store.Recipe{
		"Web": {{Slug: "a"}, {Slug: "b"}},
		"DB":  {{Slug: "c"}},
	}}
	if got := data.Count(); got != 3 {
		t.Fatalf("Count = %d, want 3", got)
	}
	if got := (&recipeListData{}).Count(); got != 0 {
		t.Fatalf("empty Count = %d, want 0", got)
	}
}
