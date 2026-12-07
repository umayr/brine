package dill

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type testLifecycleObserver struct {
	name     string
	events   *[]string
	startErr error
}

func (o testLifecycleObserver) Started() error {
	*o.events = append(*o.events, o.name+":start")
	return o.startErr
}

func (o testLifecycleObserver) Finished(error) {
	*o.events = append(*o.events, o.name+":finish")
}

func TestLifecycleObserverComposition(t *testing.T) {
	blocked := errors.New("synthetic history failure")
	for _, tt := range []struct {
		name string
		err  error
		want []string
	}{
		{"both recording", nil, []string{"request:start", "global:start", "request:finish", "global:finish"}},
		{"request start refused", blocked, []string{"request:start", "request:finish", "global:finish"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var events []string
			r := New("never-executed")
			r.ObserveLifecycle = func(context.Context, string, string) (LifecycleObserver, error) {
				return testLifecycleObserver{name: "global", events: &events}, nil
			}
			ctx := WithLifecycleObserver(context.Background(), testLifecycleObserver{name: "request", events: &events, startErr: tt.err})
			ctx, finish, err := r.observeLifecycle(ctx, "fixture", "deploy")
			if err != nil {
				t.Fatal(err)
			}
			err = markLifecycleStarted(ctx)
			if !errors.Is(err, tt.err) {
				t.Fatalf("start error %v, want %v", err, tt.err)
			}
			finish(err)
			if !reflect.DeepEqual(events, tt.want) {
				t.Fatalf("event order %v, want %v", events, tt.want)
			}
		})
	}
}
