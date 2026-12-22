package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCoordinationRefusesWithoutEchoingArguments(t *testing.T) {
	const private = "SENTINEL-private"
	dir := "/nonexistent/" + private
	valid := []string{"--state-dir", dir, "--daemon-id", "daemon-0001", "--stack", "app"}
	for name, tc := range map[string]struct {
		args []string
		code int
	}{
		"unknown action":                {[]string{private}, 2},
		"acknowledge without attesting": {append([]string{"acknowledge", "--operation-id", private}, valid...), 2},
		"inspect with an operation":     {append([]string{"inspect", "--operation-id", private}, valid...), 2},
		"two targets":                   {append([]string{"inspect", "--target-id", private}, valid...), 2},
		"unavailable state":             {append([]string{"inspect"}, valid...), 1},
	} {
		t.Run(name, func(t *testing.T) {
			var err error
			out, stderr, _ := captureCommand(t, "", func() error {
				err = runCoordination(context.Background(), tc.args)
				return nil
			})
			var exit protocolExit
			if !errors.As(err, &exit) || exit.code != tc.code {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(out, `"record":null`) || strings.Contains(out+stderr, private) {
				t.Fatalf("out=%q stderr=%q", out, stderr)
			}
		})
	}
}
