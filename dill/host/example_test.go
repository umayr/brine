package host_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/umayr/brine/dill/host"
)

// Review a deployment, apply it, lose the event stream and find out what
// happened by request ID. The example has no output, so it is compiled and not
// run.
func Example() {
	ctx := context.Background()
	recipe := host.Recipe{Root: "/srv/app", Entrypoint: "compose.pkl", Variables: map[string]string{"TAG": "1.4"}}

	// Checking a project needs Pkl only: no engine and no Host.
	pkl := host.ValidateOptions{PklPath: "/usr/local/bin/pkl", PklCacheDir: "/var/lib/dill/pkl-cache"}
	if validation, err := host.Validate(ctx, pkl, recipe, nil); err == nil {
		for _, d := range validation.Diagnostics {
			fmt.Println(d.File, d.Line, d.Message)
		}
	}

	h, err := host.Open(ctx, host.Options{
		Engine:      host.Docker,
		Socket:      "unix:///var/run/docker.sock",
		StateDir:    "/var/lib/dill/state",
		SecretsDir:  "/var/lib/dill/secrets",
		PklPath:     pkl.PklPath,
		PklCacheDir: pkl.PklCacheDir,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer h.Close()

	request := host.Request{
		Action: host.Up,
		Stack:  "app",
		Recipe: &recipe,
	}
	plan, err := h.Plan(ctx, request)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, change := range plan.Changes {
		fmt.Println(change.Verb, change.Resource.Kind, change.Resource.Name)
	}

	// Save the ID before sending: it is how the outcome is found again.
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return
	}
	requestID := hex.EncodeToString(id[:])

	// The operation must not end when the stream to the caller does.
	stream := make(chan host.Event, 64)
	go func() {
		_, _ = h.Apply(context.WithoutCancel(ctx), host.ApplyRequest{RequestID: requestID, Request: request, Digest: plan.Digest},
			func(event host.Event) {
				select {
				case stream <- event:
				default: // nobody is listening
				}
			})
	}()
	event := <-stream
	fmt.Println(event.Seq, event.Kind) // ... and then the connection is lost.

	for {
		result, err := h.Status(ctx, requestID)
		var failure *host.Error
		if errors.As(err, &failure) && failure.Reason == host.ReasonNotFound {
			// It never arrived, or has not yet. Fencing settles which.
			result, err = h.Fence(ctx, requestID)
		}
		if err != nil {
			fmt.Println(err)
			return
		}
		if result.Outcome != host.OutcomeRunning {
			fmt.Println(result.Outcome, result.Reason)
			return
		}
		time.Sleep(time.Second)
	}
}
