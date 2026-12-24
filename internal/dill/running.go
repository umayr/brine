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

// App is a Compose project to bring in as the stack called Name: all of it, or
// the Services named.
type App struct {
	Project, Name string
	Services      []string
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
	// Services are all of the project's, and none from an older agent, which
	// cannot bring in part of one. They are there too beside an error.
	Services []*agentapi.ProjectService
	// Shared is what the stack has in common with containers outside it.
	Shared []*agentapi.SharedPart
	// Version changes when the app does. It is "" from an older agent.
	Version string
}

// Apart reports whether the chosen services can be a stack without the rest.
// When not, there is no recipe.
func (r Running) Apart() bool {
	return !slices.ContainsFunc(r.Shared, func(p *agentapi.SharedPart) bool { return p.GetBlocks() })
}

// RunningError is why an app could not be brought in, in words for the person.
// It holds nothing of the app's settings.
type RunningError struct{ Message string }

func (e *RunningError) Error() string { return e.Message }

func refused(message string) error { return &RunningError{message} }

// DescribeTimeout bounds the two reads of a host that bringing in makes.
const DescribeTimeout = 40 * time.Second

// MaxApps is how many apps SeveralFromHost reads at once.
const MaxApps = agentapi.MaxDescribedProjects

// describer is a host that can describe its projects.
type describer struct {
	client   agentapi.HostServiceClient
	engine   string
	features []agentapi.Feature
}

func reach(ctx context.Context, agents HostAgents, hostID string) (describer, error) {
	unreachable := refused("The host cannot be reached. Nothing was read.")
	if agents == nil {
		return describer{}, unreachable
	}
	client, err := agents.Client(hostID)
	if err != nil {
		return describer{}, unreachable
	}
	about, err := client.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return describer{}, unreachable
	}
	engine := map[agentapi.EngineKind]string{agentapi.EngineKind_ENGINE_KIND_DOCKER: "docker", agentapi.EngineKind_ENGINE_KIND_PODMAN: "podman"}[about.GetEngine().GetKind()]
	switch {
	case about.GetAccess() != agentapi.Access_ACCESS_DEPLOY:
		return describer{}, refused("This host is read-only, so its apps cannot be brought in. Allow deploys on the host first.")
	case engine == "":
		return describer{}, refused("The host's container engine is not answering.")
	case !slices.Contains(about.GetFeatures(), agentapi.Feature_FEATURE_DESCRIBE_PROJECT):
		return describer{}, refused("This host's Brine agent is too old to bring apps in. Update it first.")
	}
	return describer{client, engine, about.GetFeatures()}, nil
}

func (d describer) several() bool {
	return slices.Contains(d.features, agentapi.Feature_FEATURE_DESCRIBE_PROJECTS)
}

// FromHost asks a host to describe a Compose project and makes the recipe for a
// stack. It stores and changes nothing. Its error is a [RunningError].
func FromHost(ctx context.Context, agents HostAgents, hostID string, app App) (Running, error) {
	if !validProject(app.Project) {
		return Running{}, refused("That is not a Compose project name.")
	}
	ctx, cancel := context.WithTimeout(ctx, DescribeTimeout)
	defer cancel()
	d, err := reach(ctx, agents, hostID)
	if err != nil {
		return Running{}, err
	}
	if d.several() {
		read, err := d.read(ctx, []App{app})
		if err != nil {
			return Running{}, err
		}
		return read[0].Running, read[0].Err
	}
	if len(app.Services) > 0 {
		return Running{}, refused("This host's Brine agent is too old to bring in part of an app. Update it first.")
	}
	described, err := d.client.DescribeProject(ctx, &agentapi.DescribeProjectRequest{Project: app.Project, Stack: app.Name})
	switch {
	case agentapi.ReasonOf(err) == agentapi.ReasonNotFound:
		return Running{}, refusal(agentapi.ProjectRefusal_PROJECT_REFUSAL_NOT_FOUND, app.Project)
	case agentapi.ReasonOf(err) == agentapi.ReasonUnsupported:
		return Running{}, refusal(agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN, app.Project)
	case agentapi.ReasonOf(err) == agentapi.ReasonLimitExceeded:
		return Running{}, refusal(agentapi.ProjectRefusal_PROJECT_REFUSAL_TOO_LARGE, app.Project)
	case err != nil:
		return Running{}, refused("The host could not read the project. Nothing was changed.")
	}
	return convertDescription(described, app.Name, d.engine)
}

// Read is one app of SeveralFromHost: Err says why it cannot be brought in.
type Read struct {
	Running
	Err error
}

// SeveralFromHost is FromHost for up to MaxApps apps of a host, read in one
// pass. The answer has one for each, in that order.
func SeveralFromHost(ctx context.Context, agents HostAgents, hostID string, apps []App) ([]Read, error) {
	if len(apps) == 0 || len(apps) > MaxApps {
		return nil, refused("Choose 1 to 20 apps.")
	}
	for _, app := range apps {
		if !validProject(app.Project) {
			return nil, refused("That is not a Compose project name.")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, DescribeTimeout)
	defer cancel()
	d, err := reach(ctx, agents, hostID)
	if err != nil {
		return nil, err
	}
	if !d.several() {
		return nil, refused("This host's Brine agent is too old to read several apps at once. Update it, or bring them in one at a time.")
	}
	return d.read(ctx, apps)
}

func (d describer) read(ctx context.Context, apps []App) ([]Read, error) {
	request := &agentapi.DescribeProjectsRequest{}
	for _, app := range apps {
		request.Projects = append(request.Projects, &agentapi.ProjectChoice{Project: app.Project, Stack: app.Name, Services: app.Services})
	}
	answer, err := d.client.DescribeProjects(ctx, request)
	switch {
	case agentapi.ReasonOf(err) == agentapi.ReasonLimitExceeded:
		return nil, refused("That is too much to read at once. Choose fewer apps.")
	case err != nil || len(answer.GetProjects()) != len(apps):
		return nil, refused("The host could not read its containers. Nothing was changed.")
	}
	var out []Read
	for i, p := range answer.GetProjects() {
		var read Read
		switch {
		case p.GetRefusal() != agentapi.ProjectRefusal_PROJECT_REFUSAL_UNSPECIFIED:
			read.Err = refusal(p.GetRefusal(), apps[i].Project)
		case (Running{Shared: p.GetShared()}).Apart():
			read.Running, read.Err = convertDescription(p.GetDescription(), apps[i].Name, d.engine)
		}
		read.Services, read.Shared, read.Version = p.GetServices(), p.GetShared(), p.GetVersion()
		out = append(out, read)
	}
	return out, nil
}

func validProject(name string) bool { return host.ValidComposeProject(name) && len(name) <= 128 }

func refusal(why agentapi.ProjectRefusal, project string) error {
	switch why {
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_NOT_FOUND:
		return refused("The host has no container of the project " + project + ".")
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_SERVICE_GONE:
		return refused("A service you chose has no container any more. Read the app again.")
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_OWN:
		return refused("This project runs Brine or its agent, so it cannot be brought in.")
	case agentapi.ProjectRefusal_PROJECT_REFUSAL_TOO_LARGE:
		return refused("The project has too many containers to bring in.")
	}
	return refused("The host could not read the project. Nothing was changed.")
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
