package hostdeploy

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
)

// A held person has access to chosen stacks. What a host or an engine says about
// one of them may name a container, a volume or a network of another, so they are
// given the stack's own names, codes and states, and none of the words. What is
// not listed here as theirs is left out: a field or a message that is new says
// nothing until someone has read what fills it.

// answers are the messages of a host's that [Shown] reads. Of any other it gives
// a held person nothing.
var answers = []proto.Message{
	&agentapi.DeployPlan{}, &agentapi.DeployResult{}, &agentapi.DeployEvent{}, &agentapi.Refusal{},
	&agentapi.ListJobsResponse{}, &agentapi.ListJobRunsResponse{},
}

// theirs are the fields of text that hold only the stack's own names, codes or
// states, and identifiers that say nothing of another.
var theirs = fieldSet(
	"DeployEvent.kind", "DeployEvent.reason", "DeployEvent.request_id", "DeployEvent.verb",
	"DeployPlan.action", "DeployPlan.asks_first", "DeployPlan.digest", "DeployPlan.imports", "DeployPlan.stack", "DeployPlan.unchecked_secrets",
	// said is what the stack's own job printed, as its logs are theirs to read.
	"NotNow.job", "NotNow.said", "NotNow.service", "PlannedAsk.jobs", "PlannedAsk.service",
	// Named by the recipe, or a container, volume or network of the stack.
	"DeployResource.kind", "DeployResource.name", "DeployResource.service",
	"DeployResult.action", "DeployResult.engine_id", "DeployResult.job", "DeployResult.outcome", "DeployResult.reason",
	"DeployResult.request_id", "DeployResult.stack",
	"DeployStep.cause", "DeployStep.kind", "DeployStep.state", "DeployedSave.service",
	"JobRun.actor", "JobRun.container", "JobRun.deploy", "JobRun.id", "JobRun.job", "JobRun.reason", "JobRun.replacement",
	"JobRun.stopped_by", "JobRun.stopped_by_deploy",
	"JobSchedule.at", "JobSchedule.day", "JobSchedule.zone", "JobStatus.name",
	"PlanCheck.id", "PlanCheck.status",
	"PlannedChange.jobs", "PlannedChange.services", "PlannedChange.verb",
	// Of the commands kept of the stack's own deploys.
	"PlannedCommand.after", "PlannedCommand.before", "PlannedCommand.job", "PlannedCommand.name", "PlannedCommand.service",
	"PlannedContainer.id", "PlannedContainer.image", "PlannedContainer.image_id",
	// before is left out of a plan that takes containers over; see unsay.
	"PlannedField.after", "PlannedField.before", "PlannedField.name",
	"PlannedHook.job", "PlannedHook.phase", "PlannedHook.services",
	"PlannedImage.id", "PlannedImage.jobs", "PlannedImage.platform", "PlannedImage.pull", "PlannedImage.reference",
	"PlannedImage.services", "PlannedImage.snapshots",
	"PlannedJob.change", "PlannedJob.job", "PlannedRemoval.service",
	"PlannedRun.job", "PlannedRun.named", "PlannedRun.run",
	"PlannedSaveSchedule.change", "PlannedSaveSchedule.service",
	// Dill names only the stack's own containers in shared_with and stops.
	"PlannedSnapshot.action", "PlannedSnapshot.image_id", "PlannedSnapshot.kind", "PlannedSnapshot.service",
	"PlannedSnapshot.shared_with", "PlannedSnapshot.snapshot_id", "PlannedSnapshot.stops",
	"Refusal.blocking_request_id", "Refusal.job", "Refusal.move_id", "Refusal.reason",
	"RemovableSnapshot.id", "RemovableSnapshot.image_id", "RemovableSnapshot.kind",
	"ResourceResult.container_id", "ResourceResult.image_id", "ResourceResult.reason", "ResourceResult.state", "ResourceResult.verb",
	"SecretGrant.name", "SecretState.status",
	"UnknownData.request_id", "UnknownData.service", "UnknownData.snapshot_id",
)

// ownWords are what is left out on purpose: a host's own words, and the lists of
// what is not the stack's.
var ownWords = fieldSet(
	"DeployEvent.detail", "DeployResult.detail", "JobRun.detail", "PlanCheck.detail", "PlanCheck.remedy",
	"PlannedChange.detail", "PlannedRemoval.why", "PlannedSnapshot.detail", "Refusal.detail", "ResourceResult.detail",
	// Containers that are not the stack's, and the recipe's mistakes in Pkl's
	// words, which can quote what it imports.
	"DeployPlan.held", "Refusal.held", "Refusal.diagnostics",
)

func fieldSet(names ...string) map[string]bool {
	out := map[string]bool{}
	for _, name := range names {
		out[name] = true
	}
	return out
}

func fieldName(f protoreflect.FieldDescriptor) string {
	return string(f.ContainingMessage().Name()) + "." + string(f.Name())
}

// Shown is m, a host's answer, as ctx's request may see it. m is not changed.
func Shown[M proto.Message](ctx context.Context, m M) M {
	if !auth.Held(ctx) || !m.ProtoReflect().IsValid() {
		return m
	}
	name := m.ProtoReflect().Descriptor().FullName()
	if !slices.ContainsFunc(answers, func(a proto.Message) bool { return a.ProtoReflect().Descriptor().FullName() == name }) {
		return m.ProtoReflect().New().Interface().(M)
	}
	out := proto.Clone(m).(M)
	unsay(out.ProtoReflect())
	return out
}

// unsay takes out of m all that is not listed as theirs.
func unsay(m protoreflect.Message) {
	// A newer agent's fields are not known to be anything.
	m.SetUnknown(nil)
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		text := func(f protoreflect.FieldDescriptor) bool {
			return f.Kind() == protoreflect.StringKind || f.Kind() == protoreflect.BytesKind
		}
		switch {
		case ownWords[fieldName(f)]:
			m.Clear(f)
		case f.IsMap():
			if (text(f.MapKey()) || text(f.MapValue())) && !theirs[fieldName(f)] {
				m.Clear(f)
			} else if f.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, x protoreflect.Value) bool { unsay(x.Message()); return true })
			}
		case f.Message() == nil:
			if text(f) && !theirs[fieldName(f)] {
				m.Clear(f)
			}
		case f.IsList():
			for i := range v.List().Len() {
				unsay(v.List().Get(i).Message())
			}
		default:
			unsay(v.Message())
		}
		return true
	})
	// Taking over compares the recipe with a container Dill did not make, so
	// what was there before is another project's.
	plan, ok := m.Interface().(*agentapi.DeployPlan)
	if !ok || !slices.ContainsFunc(plan.GetChanges(), func(c *agentapi.PlannedChange) bool { return c.GetVerb() == string(host.VerbTakeOver) }) {
		return
	}
	for _, c := range plan.GetChanges() {
		c.Container = nil
		for _, field := range c.GetFields() {
			field.Before = ""
		}
	}
}

// ShownRecord is rec as ctx's request may see it. rec is not changed. What of it
// cannot be read is left out rather than shown as it is.
func ShownRecord(ctx context.Context, rec *Record) *Record {
	if rec == nil || !auth.Held(ctx) {
		return rec
	}
	out := *rec
	out.decoded = nil
	out.OtherVolumes, out.HostRemovals = nil, nil
	if len(rec.Plan) > 0 {
		out.Plan = []byte("{}")
		if plan, err := PlanOf(rec); err == nil {
			if said, err := protojson.Marshal(Shown(ctx, plan)); err == nil {
				out.Plan = said
			}
		}
	}
	if len(rec.Result) > 0 {
		out.Result = nil
		if res := ResultOf(rec); res != nil {
			if said, err := protojson.Marshal(Shown(ctx, res)); err == nil {
				out.Result = said
			}
		}
	}
	return &out
}

// ShownError is err as ctx's request may see it: a refusal keeps its code.
func ShownError(ctx context.Context, err error) error {
	var refused *Refused
	if !auth.Held(ctx) || !errors.As(err, &refused) {
		return err
	}
	return &Refused{Refusal: Shown[*agentapi.Refusal](ctx, refused.Refusal)}
}
