package hostdeploy

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

// Every field of text that Shown can meet is listed as the stack's own, or as
// left out. A new one fails here until someone has read what fills it.
func TestEveryFieldShownIsDecided(t *testing.T) {
	met, seen := map[string]bool{}, map[protoreflect.FullName]bool{}
	var walk func(protoreflect.MessageDescriptor)
	walk = func(d protoreflect.MessageDescriptor) {
		if seen[d.FullName()] {
			return
		}
		seen[d.FullName()] = true
		for i := range d.Fields().Len() {
			f := d.Fields().Get(i)
			name := fieldName(f)
			met[name] = true
			if ownWords[name] {
				continue // left out whole, whatever is in it
			}
			values := []protoreflect.FieldDescriptor{f}
			if f.IsMap() {
				values = []protoreflect.FieldDescriptor{f.MapKey(), f.MapValue()}
			}
			for _, v := range values {
				switch {
				case v.Message() != nil:
					walk(v.Message())
				case v.Kind() == protoreflect.StringKind || v.Kind() == protoreflect.BytesKind:
					if !theirs[name] {
						t.Errorf("%s holds text and is in neither theirs nor ownWords", name)
					}
				}
			}
		}
	}
	for _, m := range answers {
		walk(m.ProtoReflect().Descriptor())
	}
	for _, list := range []map[string]bool{theirs, ownWords} {
		for name := range list {
			if !met[name] {
				t.Errorf("%s is listed and no answer has it", name)
			}
		}
	}
	for name := range theirs {
		if ownWords[name] {
			t.Errorf("%s is listed twice", name)
		}
	}
}

func TestATakeOverShowsNothingOfWhatWasThere(t *testing.T) {
	plan := &agentapi.DeployPlan{Changes: []*agentapi.PlannedChange{
		{Verb: string(host.VerbTakeOver), Resource: &agentapi.DeployResource{Name: "web"}},
		{Verb: string(host.VerbRecreate), Container: &agentapi.PlannedContainer{Image: "foreign:1"},
			Fields: []*agentapi.PlannedField{{Name: "network", Before: "foreign-net", After: "own-net"}}},
	}}
	shown := proto.Clone(plan).(*agentapi.DeployPlan)
	unsay(shown.ProtoReflect())
	change := shown.GetChanges()[1]
	if change.GetContainer() != nil || change.GetFields()[0].GetBefore() != "" || change.GetFields()[0].GetAfter() != "own-net" {
		t.Error(change)
	}
	// Otherwise what was there is the stack's own.
	plan.Changes = slices.Delete(plan.Changes, 0, 1)
	unsay(plan.ProtoReflect())
	if plan.GetChanges()[0].GetFields()[0].GetBefore() != "foreign-net" {
		t.Error(plan)
	}
}
