package orchestrator

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/envhelper"
)

func TestRealCommand(t *testing.T) {
	image := ImageCommand{Entrypoint: []string{"/entry"}, Cmd: []string{"serve"}}
	for _, tc := range []struct {
		of                  ImageCommand
		entrypoint, command []string
		want                string
	}{
		{image, nil, nil, "[/entry] [serve]"},
		{image, nil, []string{"migrate"}, "[/entry] [migrate]"},
		{image, []string{"/own"}, nil, "[/own] []"},
		{image, []string{"/own"}, []string{"a"}, "[/own] [a]"},
		{image, []string{""}, []string{"a"}, "[] [a]"},
		{ImageCommand{Cmd: []string{"sh"}}, nil, nil, "[] [sh]"},
	} {
		entrypoint, command := realCommand(tc.of, tc.entrypoint, tc.command)
		if got := fmt.Sprint(entrypoint, command); got != tc.want {
			t.Errorf("%v %v: %s, want %s", tc.entrypoint, tc.command, got, tc.want)
		}
	}
}

type imageCommand ImageCommand

func (i imageCommand) ImageCommand(context.Context, string) (ImageCommand, error) {
	return ImageCommand(i), nil
}

func TestVariablesThatCannotBeSetAreRefused(t *testing.T) {
	secrets := []config.ResolvedSecret{{Name: "db", Variable: "PASSWORD", Target: "/run/secrets/db", HostPath: "/nowhere/app/db"}}
	app := imageCommand{OS: "linux", Arch: "amd64", Cmd: []string{"app"}}
	refused := func(image imageCommand, want string) {
		t.Helper()
		if err := PrepareVariables(context.Background(), image, "img", nil, nil, secrets); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: %v", image, err)
		}
	}
	refused(imageCommand{OS: "linux", Arch: "arm", Cmd: app.Cmd}, "amd64 or arm64")
	refused(imageCommand{OS: "windows", Arch: "amd64", Cmd: app.Cmd}, "Linux image")
	if _, err := envhelper.Binary("amd64"); err != nil {
		refused(app, "this build of Dill has no helper")
	}
	// Nothing is read for secrets without variables.
	if err := PrepareVariables(context.Background(), nil, "img", nil, nil, []config.ResolvedSecret{{Name: "db"}}); err != nil {
		t.Fatal(err)
	}
}

func TestTheHelperIsNotReadAsTheContainersOwn(t *testing.T) {
	helper := config.VolumeMount{Type: "bind", Source: "/var/lib/dill/secrets/.helpers/env-abc", Target: config.VariableHelperTarget, ReadOnly: true}
	other := config.VolumeMount{Type: "volume", Source: "data", Target: "/data"}
	live := func() *LiveConfig {
		return &LiveConfig{
			SystemLabels: map[string]string{SecretFilesLabel: "1"},
			Entrypoint:   []string{config.VariableHelperTarget, "PASSWORD=db=/run/secrets/db", "--", "/entry", "--"},
			Command:      []string{"serve"},
			Volumes:      []config.VolumeMount{helper, other},
		}
	}
	l := live()
	l.readHelper()
	want := live()
	want.Entrypoint, want.Volumes, want.SecretVariables = []string{"/entry", "--"}, []config.VolumeMount{other}, map[string]string{"PASSWORD": "db"}
	if !reflect.DeepEqual(l, want) {
		t.Fatalf("%+v", l)
	}
	// Without the helper's mount it is someone's own entrypoint.
	l, want = live(), live()
	l.Volumes, want.Volumes = []config.VolumeMount{other}, []config.VolumeMount{other}
	l.readHelper()
	if !reflect.DeepEqual(l, want) {
		t.Fatalf("%+v", l)
	}
}
