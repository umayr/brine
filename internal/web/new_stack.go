package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/catalog"
	"github.com/umayr/brine/internal/engine"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/gitcred"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/recipes"
	"github.com/umayr/brine/internal/store"
)

// New stack is the apps of every catalog, each opening its own short form, and
// beside its title the other ways to make a stack. Where there is no stack yet
// it is also the Dashboard.

type newStackData struct {
	pageData
	// First is set where it is the Dashboard of a Brine with no stacks, and
	// Alerts then what needs a person all the same.
	First  bool
	Alerts []dashAlert
	// Engine is why this machine's engine cannot be reached, or nil.
	Engine *engineHelp
	// NoApps leaves the apps and the other ways out: nothing could run them.
	NoApps bool
	Apps   []appTile
	Unread []apiCatalogProblem
	Bring  []bringHost
	// Ways are the page's tabs.
	Ways       []newWay
	DefaultPkl string
	// Hosts are the paired ones a new stack can be on beside this machine.
	Hosts []catalogHostChoice
	// Here is the name of Brine's own host.
	Here               string
	Snippets           map[string][]*store.Recipe
	SnippetCompletions []map[string]string
	// LocalDeploys is set when local stacks deploy through Brine's own agent, so
	// Git auto-deploy runs for them.
	LocalDeploys bool
	Defaults     gitDefaults
}

// newWay is a way to make a stack: a tab, and the panel with the ID new-NAME.
type newWay struct {
	Name, Label string
	Count       int
	Open        bool
}

// newWays are the ways a page offers, with the one that source names open, or
// the first.
func newWays(source string, running []bringHost) []newWay {
	ways := []newWay{{Name: "catalog", Label: "Apps"}, {Name: "compose", Label: "Compose"}, {Name: "git", Label: "Git"}, {Name: "pkl", Label: "Pkl"}}
	if len(running) > 0 {
		count := 0
		for _, on := range running {
			count += len(on.Projects)
		}
		ways = append(ways, newWay{Name: "running", Label: "Running", Count: count})
	}
	open := max(0, slices.IndexFunc(ways, func(w newWay) bool { return w.Name == source }))
	ways[open].Open = true
	return ways
}

// appTile is one app of the page. Form is where its form is read from when it
// is opened.
type appTile struct {
	Name, About, Form string
	// Icon is one of Brine's own, or "" and the tile shows Letter.
	Icon, Letter string
	// From is the repository of an added catalog, and empty for Brine's own.
	From string
}

func newAppTile(name, about, icon, form string) appTile {
	first, _ := utf8.DecodeRuneInString(name)
	t := appTile{Name: name, About: about, Form: form, Letter: strings.ToUpper(string(first))}
	if icons, err := loadIcons(); err == nil && icons[icon] != "" {
		t.Icon = icon
	}
	return t
}

// bringHost is what runs on a host under Compose and can be brought in.
type bringHost struct {
	ID, Name string
	Projects []string
	// Unread is set when the host was not read, so that what runs is not known.
	Unread bool
}

func (h *stackPages) stackNew(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("project") {
		h.bring.bringPage(w, r)
		return
	}
	d, _ := h.newStack(r, h.head(r, "stacks").under("/stacks"))
	h.render(w, "stacks/new.html", d)
}

// newStack reads what New stack shows, and the request with that read.
func (h *stackPages) newStack(r *http.Request, head pageData) (*newStackData, *http.Request) {
	byCategory, _ := h.Recipes.ListByCategory()
	d := &newStackData{
		pageData:           head,
		DefaultPkl:         defaultStackPkl(h.Engine),
		Snippets:           byCategory,
		SnippetCompletions: h.editor.snippetCompletions(),
		LocalDeploys:       h.Deploys.LocalOn(),
		Defaults:           h.gitDefaults(),
		Hosts:              h.catalogHostChoices(false),
		Here:               h.machineName(r.Context()),
	}
	shelves, unreadable := h.catalog.catalogShelves()
	apps, unread := listedApps(shelves)
	for _, app := range apps {
		t := newAppTile(app.Name, app.About, app.Icon, "/web/catalog/"+url.PathEscape(app.Source)+"/"+url.PathEscape(app.ID))
		if app.Source != catalog.BuiltinSource {
			t.From = app.From
		}
		d.Apps = append(d.Apps, t)
	}
	for _, recipe := range recipes.All() {
		d.Apps = append(d.Apps, newAppTile(recipe.Title, recipe.Summary, recipe.Icon, "/web/recipe-stacks/"+recipe.ID))
	}
	// Apps of one name stay beside each other, each with whose it is.
	slices.SortStableFunc(d.Apps, func(a, b appTile) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	if d.Unread = unread; unreadable {
		d.Unread = append(d.Unread, apiCatalogProblem{From: "The added catalogs", Problem: "their list cannot be read"})
	}

	ages := map[string]time.Duration{}
	if h.fleetOn(r) {
		for _, host := range h.fleet.dir.List() {
			ages[host.ID] = attentionReread
		}
	}
	wait, stop := liveContext(r)
	defer stop()
	live := h.readLive(wait, ages)
	if live.containersErr != nil && !live.reading {
		d.Engine = h.engineHelp(r.Context())
	}
	d.Bring = h.running(r, live)
	d.Ways = newWays(r.URL.Query().Get("source"), d.Bring)
	return d, withLive(r, live)
}

// running names, for each host that was read, the Compose projects with
// something running that can be brought in, this machine first.
func (h *stackPages) running(r *http.Request, live *liveRead) []bringHost {
	if !mayOf(r).CanOwn() {
		return nil
	}
	names, stacks := h.hostNames(r.Context()), h.containers.brineStacks()
	var out []bringHost
	for id, on := range live.hosts {
		// Why this machine was not read is said at the top of the page.
		if id == hostdeploy.LocalHost && !on.known && !on.reading {
			continue
		}
		host := bringHost{ID: id, Name: names[id], Unread: !on.known}
		var list []engine.ContainerInfo
		for _, of := range on.by {
			list = append(list, of...)
		}
		for _, g := range containerTree(id, host.Name, h.addressName(id), h.containers.marked(id, stacks, list), stacks, false).Others {
			if g.Bring != "" && slices.ContainsFunc(g.Members, func(c ctrMember) bool { return c.State == "running" }) {
				host.Projects = append(host.Projects, g.Name)
			}
		}
		if len(host.Projects) > 0 || host.Unread {
			slices.Sort(host.Projects)
			out = append(out, host)
		}
	}
	slices.SortFunc(out, func(a, b bringHost) int {
		return cmp.Or(compareBool(a.ID != hostdeploy.LocalHost, b.ID != hostdeploy.LocalHost), strings.Compare(a.Name, b.Name))
	})
	return out
}

func defaultStackPkl(engine string) string {
	return fmt.Sprintf(`amends "%s"

name = "my-app"
engine = "%s"
services {
  ["web"] {
    image = "docker.io/library/nginx:alpine"
    ports {
      ["web"] { target = 80; published = 8081 }
    }
  }
}
`, pkl.SchemaURI, cmp.Or(engine, "docker"))
}

// ---------------------------------------------------------------- one app's form

// appForm is the form of a catalog's app or of a ready-made stack.
type appForm struct {
	// ID starts the ID of each of its elements.
	ID, Post, About, Website string
	// From is the repository of an added catalog, and empty for Brine's own.
	From string
	// Name is the stack name it starts with. StrictName is set where the name
	// also names secret files.
	Name       string
	StrictName bool
	// Hosts are the paired ones, Here the name of Brine's own, and HereWhy why
	// it cannot be chosen.
	Hosts         []catalogHostChoice
	Here, HereWhy string
	// First is what a person has to say, and More what can stay as it is.
	First, More []appField
	// NoSecrets is why Brine cannot store this app's secrets, and Refused is
	// set where the app then cannot be made at all.
	NoSecrets string
	Refused   bool
}

// appField is one input of an app's form, as ui/catalog-input draws it.
type appField struct {
	Input           catalog.Input
	ID, Name, Value string
	Label, Help     string
}

func newAppField(form string, in catalog.Input, value string) appField {
	// What a label says after its name is help.
	label, help, _ := strings.Cut(in.Label, ", ")
	if label == "" {
		label, help = in.Label, ""
	}
	if in.Generate {
		help = "Leave empty and Brine makes one up. It is not shown."
	} else if help != "" {
		help = capitalize(help) + "."
	}
	return appField{Input: in, ID: form + "-" + in.Name, Name: "input_" + in.Name, Value: value, Label: label, Help: help}
}

// MoreLabel names what the form keeps closed: "Name, port, time zone".
func (f appForm) MoreLabel() string {
	const shown = 3
	names := []string{"Name"}
	for _, field := range f.More {
		names = append(names, midSentence(field.Label))
	}
	if len(names) > shown {
		return strings.Join(names[:shown], ", ") + " and " + fmt.Sprint(len(names)-shown) + " more"
	}
	return strings.Join(names, ", ")
}

// midSentence is a label without its capital, but for one such as "SMTP host".
func midSentence(label string) string {
	first, size := utf8.DecodeRuneInString(label)
	if next, _ := utf8.DecodeRuneInString(label[size:]); unicode.IsUpper(next) {
		return label
	}
	return string(unicode.ToLower(first)) + label[size:]
}

// formHost is the host a new stack is to be on, from the name its address has
// or its ID: "" for this machine.
func (h *Handler) formHost(name string) (string, error) {
	if name == "" || name == hosts.LocalName {
		return "", nil
	}
	if h.Deploys.PairedOn() {
		if id, ok := hosts.ByAddressName(h, name); ok {
			if _, paired := h.fleet.dir.Get(id); paired {
				return id, nil
			}
		}
	}
	return "", errors.New("is not a paired host")
}

// freeName is a name no stack of host has yet: the app's own, else with a
// number.
func (h *Handler) freeName(host, id string) string {
	name := id
	for n := 2; n < 100; n++ {
		if err := h.Stacks.NameFree(host, name, ""); err == nil {
			break
		}
		name = fmt.Sprintf("%s-%d", id, n)
	}
	return name
}

// ---------------------------------------------------------------- answers

// entryProblem is what is wrong with one entry of a form. Entry is the field's
// name, or empty for the form as a whole; Label is what the field is called.
type entryProblem struct{ Entry, Label, Why string }

func (p entryProblem) String() string {
	if p.Label == "" {
		return p.Why
	}
	return p.Label + ": " + p.Why
}

// inWords is each problem as one line, for an answer that is not a form.
func inWords[P fmt.Stringer](problems []P) []string {
	said := make([]string, len(problems))
	for i, p := range problems {
		said[i] = p.String()
	}
	return said
}

// Words is the problem said beside its entry.
func (p entryProblem) Words() string { return capitalize(p.Why) }

// refuseEntries says that nothing was made. The page puts each problem under
// its entry, where the form has data-entries.
func (h *Handler) refuseEntries(w http.ResponseWriter, title string, problems ...entryProblem) {
	audit.Failed(w)
	h.render(w, "refused-entries", struct {
		Title    string
		Problems []entryProblem
	}{title, problems})
}

// nameProblem is a stack name that cannot be had, or an error that is not about
// the name.
func nameProblem(entry, name string, err error) entryProblem {
	if taken := (*store.ExistsError)(nil); errors.As(err, &taken) || store.ValidateNewStackName(name) != nil {
		return entryProblem{Entry: entry, Why: err.Error()}
	}
	return entryProblem{Why: err.Error()}
}

func gitProblem(name string, err error) entryProblem {
	if taken := (*store.ExistsError)(nil); errors.As(err, &taken) {
		return nameProblem("name", name, taken)
	}
	p := entryProblem{Why: gitpkg.CreateFailure(err)}
	module := (*gitpkg.SubmoduleError)(nil)
	switch {
	case errors.Is(err, gitpkg.ErrNoGit), errors.As(err, &module):
	case errors.Is(err, gitpkg.ErrNoBranch):
		p.Entry = "git_branch"
	case errors.Is(err, gitpkg.ErrNoEntrypoint):
		p.Entry = "git_entrypoint"
	case errors.Is(err, gitcred.ErrPasswordInURL), errors.Is(err, gitpkg.ErrSignIn), errors.Is(err, gitpkg.ErrClone):
		p.Entry = "git_url"
	}
	return p
}

// madeLocation is the page of a stack just made. It says what is left to do;
// with nothing left, a form that asked for a plan gets one.
func madeLocation(r *http.Request, at string, left url.Values) string {
	location := stackHref(at)
	switch {
	case len(left) > 0:
		return location + "?" + left.Encode()
	case r.PostForm.Get("plan") != "" && auth.CookieAuthenticated(r):
		return location + "?plan=1"
	}
	return location
}
