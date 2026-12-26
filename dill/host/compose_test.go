package host_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func TestConvertCompose(t *testing.T) {
	t.Parallel()
	const compose = "services:\n  web:\n    image: nginx\n    volumes: ['data:/data']\nvolumes:\n  data:\n"
	got, err := host.ConvertCompose(compose, "", host.ComposeOptions{Name: "shop", Engine: "podman", PinVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	recipe := string(got.Pkl)
	for _, want := range []string{`amends "dill:schema@`, `name = "shop"`, `engine = "podman"`, `engineName = "shop_data"`} {
		if !strings.Contains(recipe, want) {
			t.Errorf("recipe lacks %q:\n%s", want, recipe)
		}
	}
	got, err = host.ConvertCompose("services:\n  web: {image: nginx, build: .}\n", "", host.ComposeOptions{})
	var problems host.ComposeProblems
	if !errors.As(err, &problems) || len(problems) != 1 || problems[0].Field != "build" || got.Pkl != nil {
		t.Fatalf("got %v", err)
	}
	if _, err = host.ConvertCompose(strings.Repeat(" ", host.MaxComposeBytes+1), "", host.ComposeOptions{}); err == nil {
		t.Fatal("an input over the limit was read")
	}
}
