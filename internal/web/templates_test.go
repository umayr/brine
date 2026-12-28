package web

import (
	"bytes"
	"errors"
	"html/template"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

func TestParseTemplates(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatalf("parseTemplates: %v", err)
	}

	for _, name := range []string{
		"dashboard.html",
		"settings/appearance.html",
		"settings/general.html",
		"stacks/index.html",
		"stacks/new.html",
		"stacks/detail.html",
		"stacks/editor.html",
		"containers/index.html",
		"containers/detail.html",
		"images/index.html",
		"recipes/index.html",
		"recipes/editor.html",
		"container-tree",
		"stack-containers",
		"image-rows",
	} {
		if ts[name] == nil {
			t.Errorf("template %q not found", name)
		}
	}
}

// Escaping follows every {{template}} of a set, in branches not taken too, so a
// component that a page draws and was not given shows whatever the data.
func TestEveryPageHasTheComponentsItDraws(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range ts {
		var escape *template.Error
		if err := page.Execute(io.Discard, nil); errors.As(err, &escape) {
			t.Errorf("%s: %v", name, err)
		}
	}
	short := template.Must(template.New("page").Parse(`{{if false}}{{template "ui/none"}}{{end}}`))
	var escape *template.Error
	if err := short.Execute(io.Discard, nil); !errors.As(err, &escape) {
		t.Errorf("a missing component is not noticed: %v", err)
	}
}

// Every component parses, one that nothing draws too, and has a name of its own.
func TestComponentsAreWhole(t *testing.T) {
	t.Parallel()
	ui, err := readComponents(templateFS)
	if err != nil {
		t.Fatal(err)
	}
	defined := map[string]string{}
	for p, src := range ui.files {
		set, err := template.New(p).Funcs(funcMap).Parse(src)
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		for _, d := range set.Templates() {
			if d.Name() == p {
				continue
			}
			if other := defined[d.Name()]; other != "" {
				t.Errorf("%s is defined in %s and %s", d.Name(), other, p)
			}
			defined[d.Name()] = p
			if ui.home[d.Name()] != p {
				t.Errorf("%s of %s is not found", d.Name(), p)
			}
		}
	}
}

// A page holds the components it draws, not all of them: that took 170 MB.
func TestPagesHoldOnlyWhatTheyDraw(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	if ts["dashboard.html"].Lookup("ui/deploy-steps") != nil {
		t.Error("the Dashboard holds the steps of a deploy, which it does not draw")
	}
}

func TestProductionPagesExecute(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	stack := &store.Stack{ID: "example", Name: "example", Entrypoint: "compose.pkl"}
	for page, data := range map[string]any{
		"dashboard.html":           &dashboardData{},
		"settings/appearance.html": pageData{Page: "settings"},
		"settings/general.html":    &generalSettingsData{pageData: pageData{Page: "settings"}, BrowserSession: true},
		"stacks/index.html":        &stackListData{View: viewTable},
		"stacks/new.html":          &newStackData{},
		"stacks/detail.html":       &stackDetailData{Ref: "local/demo", Stack: stack, Files: []string{"compose.pkl"}},
		"stacks/editor.html":       &stackEditorData{Ref: "local/demo", Stack: stack, ActiveFile: "compose.pkl"},
		"containers/index.html":    &containerListData{},
		"containers/detail.html":   &containerDetailData{Container: &engine.ContainerInfo{ID: "abc", State: "running"}},
		"images/index.html":        &imageListData{},
		"recipes/index.html":       &recipeListData{ByCategory: map[string][]*store.Recipe{"test": {{Name: "example", Slug: "example"}}}},
		"recipes/editor.html":      &recipeEditorData{Recipe: &store.Recipe{Name: "example", Slug: "example"}},
	} {
		t.Run(page, func(t *testing.T) {
			var out bytes.Buffer
			if err := ts[page].Execute(&out, data); err != nil {
				t.Fatalf("execute %s: %v", page, err)
			}
			body := out.String()
			for _, want := range []string{"<!DOCTYPE html>", "/static/theme.css", "/static/vendor/brine.css", `href="/settings"`} {
				if !strings.Contains(body, want) {
					t.Errorf("page missing %q", want)
				}
			}
		})
	}
}

func TestImageRowsUntagged(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatalf("parseTemplates: %v", err)
	}
	data := imageRowsData{Images: []imageRow{{ImageInfo: engine.ImageInfo{
		ID:      "abcdef123456",
		Tags:    nil,
		Size:    1024,
		Created: time.Now(),
	}}}}
	var buf bytes.Buffer
	if err := ts["image-rows"].Execute(&buf, data); err != nil {
		t.Fatalf("image-rows with untagged image: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "untagged") {
		t.Errorf("expected untagged placeholder, got %q", out)
	}
	if !strings.Contains(out, `data-name="abcdef123456"`) {
		t.Errorf("expected the ID where a tag would name the image, got %q", out)
	}
}
