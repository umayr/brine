package dill

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/pkl"
)

// HostAgents reaches the agent of a host, Brine's own included.
type HostAgents interface {
	Client(id string) (agentapi.HostServiceClient, error)
}

// Running is the recipe of an app that runs on a host, and what to know of it.
type Running struct {
	// Result.Values are environment values: they are saved as variables and
	// never shown.
	Result host.ComposeResult
	// Blockers are what the app may not work without and Dill cannot do.
	Blockers []string
	// Volumes and Folders are those the recipe uses as they are.
	Volumes, Folders []string
}

// RunningError is why an app could not be brought in, in words for the person.
// It holds nothing of the app's settings.
type RunningError struct{ Message string }

func (e *RunningError) Error() string { return e.Message }

func refused(message string) error { return &RunningError{message} }

// DescribeTimeout bounds the two reads of a host that FromHost makes.
const DescribeTimeout = 40 * time.Second

// FromHost asks a host to describe a Compose project and makes the recipe for a
// stack called name. It stores and changes nothing. Its error is a
// [RunningError].
func FromHost(ctx context.Context, agents HostAgents, hostID, project, name string) (Running, error) {
	var none Running
	if !host.ValidComposeProject(project) || len(project) > 128 {
		return none, refused("That is not a Compose project name.")
	}
	ctx, cancel := context.WithTimeout(ctx, DescribeTimeout)
	defer cancel()
	unreachable := refused("The host cannot be reached. Nothing was read.")
	if agents == nil {
		return none, unreachable
	}
	client, err := agents.Client(hostID)
	if err != nil {
		return none, unreachable
	}
	about, err := client.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return none, unreachable
	}
	engine := map[agentapi.EngineKind]string{agentapi.EngineKind_ENGINE_KIND_DOCKER: "docker", agentapi.EngineKind_ENGINE_KIND_PODMAN: "podman"}[about.GetEngine().GetKind()]
	switch {
	case about.GetAccess() != agentapi.Access_ACCESS_DEPLOY:
		return none, refused("This host is read-only, so its apps cannot be brought in. Allow deploys on the host first.")
	case engine == "":
		return none, refused("The host's container engine is not answering.")
	case !slices.Contains(about.GetFeatures(), agentapi.Feature_FEATURE_DESCRIBE_PROJECT):
		return none, refused("This host's Brine agent is too old to bring apps in. Update it first.")
	}
	described, err := client.DescribeProject(ctx, &agentapi.DescribeProjectRequest{Project: project, Stack: name})
	switch {
	case agentapi.ReasonOf(err) == agentapi.ReasonNotFound:
		return none, refused("The host has no container of the project " + project + ".")
	case agentapi.ReasonOf(err) == agentapi.ReasonUnsupported:
		return none, refused("This project runs Brine or its agent, so it cannot be brought in.")
	case agentapi.ReasonOf(err) == agentapi.ReasonLimitExceeded:
		return none, refused("The project has too many containers to bring in.")
	case err != nil:
		return none, refused("The host could not read the project. Nothing was changed.")
	}
	return convertDescription(described, name, engine)
}

func convertDescription(d *agentapi.DescribeProjectResponse, name, engine string) (Running, error) {
	var none Running
	options := host.ComposeOptions{Name: name, Engine: engine, VariablePrefix: configvars.Prefix,
		Environment: map[string]map[string]string{}, Comments: d.GetNotes()}
	for service, values := range d.GetEnvironment() {
		options.Environment[service] = values.GetValues()
	}
	compose, out := d.GetCompose(), Running{Blockers: d.GetBlockers()}
	result, err := host.ConvertCompose(compose, pkl.SchemaURI, options)
	// A setting the converter cannot take is left out and said, rather than
	// losing the whole app. Dropping the image or the mounts would leave no app
	// or no data, so those stay problems.
	for range 3 {
		var problems host.ComposeProblems
		if !errors.As(err, &problems) {
			break
		}
		rest, dropped := without(compose, problems)
		if len(dropped) == 0 {
			break
		}
		compose, out.Blockers = rest, append(out.Blockers, dropped...)
		result, err = host.ConvertCompose(compose, pkl.SchemaURI, options)
	}
	var problems host.ComposeProblems
	if errors.As(err, &problems) {
		var said []string
		for _, p := range problems {
			said = append(said, strings.TrimPrefix(p.Service+": "+p.Field+": "+p.Message, ": "))
		}
		return none, refused("This app cannot be brought in. " + strings.Join(said, ". ") + ".")
	}
	if err != nil {
		return none, refused("This app cannot be brought in: its settings do not make a recipe Dill accepts.")
	}
	if err := variablesFit(result); err != nil {
		return none, refused(err.Error())
	}
	out.Result = result
	var used struct {
		Services map[string]struct {
			Volumes []struct{ Type, Source string }
		}
		Volumes map[string]struct{ Name string }
	}
	if err := yaml.Unmarshal([]byte(compose), &used); err != nil {
		return none, refused("The host's answer could not be read.")
	}
	for _, v := range used.Volumes {
		out.Volumes = append(out.Volumes, v.Name)
	}
	for _, s := range used.Services {
		for _, v := range s.Volumes {
			if v.Type == "bind" {
				out.Folders = append(out.Folders, strings.ReplaceAll(v.Source, "$$", "$"))
			}
		}
	}
	slices.Sort(out.Volumes)
	slices.Sort(out.Folders)
	out.Folders = slices.Compact(out.Folders)
	return out, nil
}

// without takes each problem's setting out of its service, and says which.
func without(compose string, problems host.ComposeProblems) (string, []string) {
	var doc map[string]any
	if yaml.Unmarshal([]byte(compose), &doc) != nil {
		return compose, nil
	}
	services, _ := doc["services"].(map[string]any)
	var dropped []string
	for _, p := range problems {
		service, _ := services[p.Service].(map[string]any)
		if _, set := service[p.Field]; !set || p.Field == "image" || p.Field == "volumes" {
			continue
		}
		delete(service, p.Field)
		dropped = append(dropped, p.Service+": "+p.Field+" is left out: "+p.Message+".")
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return compose, nil
	}
	return string(out), dropped
}
