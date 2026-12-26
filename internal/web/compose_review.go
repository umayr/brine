package web

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/dill"
)

// composeWarning is what a person has to act on, or could be hurt by, before
// they create the stack. It is shown at once.
type composeWarning struct {
	Text  string
	Names string
	// Secrets counts the names, for the link that says to move them to secrets.
	Secrets int
}

// composeNotes are the other notes on one file, or with no File on them all.
type composeNotes struct {
	File  string
	Notes []string
}

// noteFile is the file or service a comment of the recipe starts with.
var noteFile = regexp.MustCompile(`^([^\s:]+): (.+)$`)

// review sorts what there is to say about a recipe into what is shown at once
// and what is behind one line.
func (c *composeResult) review() {
	warn := func(text string, names []string) {
		c.Warnings = append(c.Warnings, composeWarning{Text: text, Names: strings.Join(names, ", ")})
	}
	result := c.Result
	if c.Running {
		if c.Quadlet {
			warn("systemd still runs these containers. The stack's page gives the command that stops them.", nil)
		} else {
			warn("Compose still runs this app. Remove its containers, keeping the volumes, before you deploy.", nil)
		}
	}
	if slices.Contains(result.Notes, dill.PodmanOnDocker) {
		warn("These are Podman's files: Docker does not have their volumes.", nil)
	}
	if q := result.Quadlet; q != nil && len(q.Lacks) > 0 {
		warn("Needed before you deploy, and not made by the recipe:", q.Lacks)
	}
	var secrets []string
	for _, s := range result.Secrets {
		name := s.Service + " · " + s.Key
		if s.Line > 0 {
			name += fmt.Sprintf(" (line %d)", s.Line)
		}
		secrets = append(secrets, name)
	}
	if len(secrets) > 0 {
		text := "Secret in plain text:"
		if len(secrets) > 1 {
			text = "Secrets in plain text:"
		}
		warn(text, secrets)
		c.Warnings[len(c.Warnings)-1].Secrets = len(secrets)
	}
	var required, optional []string
	for _, v := range c.Fill {
		if v.Required {
			required = append(required, v.Name)
		} else {
			name := v.Name
			if value, ok := c.Defaults[name]; ok && value != "" {
				name += " (" + value + ")"
			}
			optional = append(optional, name)
		}
	}
	if len(required) > 0 {
		warn("Set on the Variables tab before you plan:", required)
	}
	if len(result.Folders) > 0 {
		warn("Add what the app reads there to the stack's files, or it starts without:", result.Folders)
	}

	var general []string
	say := func(format string, args ...any) { general = append(general, fmt.Sprintf(format, args...)) }
	volumes := "volume"
	if len(result.Volumes) != 1 {
		volumes = "volumes"
	}
	switch {
	case c.Running && len(result.Volumes) > 0:
		of := ""
		if !c.Quadlet {
			of = " of project " + result.Project
		}
		say("Uses the existing %s%s, with the data as it is: %s. Check these names against the volumes on the target.", volumes, of, strings.Join(result.Volumes, ", "))
	case c.Running && c.Quadlet:
		say("No volume of its own to take over. Mounted folders are used where they are.")
	case c.Running:
		say("The file has no named volumes of its own, so there is none to take over. Mounted folders are used where they are.")
	case c.Quadlet:
		say("Volumes are new and empty, except those that none of the files makes: they must exist.")
	default:
		say("Volumes are new and empty, except those the file marks external.")
	}
	switch {
	case c.Running && c.Quadlet:
		say("Containers keep the names Podman gave them. The stack's own network is named %s.", c.Stack)
	case c.Running:
		say("A container without container_name is named %s_service, and the stack's own network %s, not as Compose named them. Change anything that refers to the old names.", c.Stack, c.Stack)
	}
	if len(c.Filled) > 0 {
		say("Create also saves these variables of the stack, with the values from the env files: %s.", strings.Join(c.Filled, ", "))
	}
	if len(optional) > 0 {
		say("These variables have a default. Set them on the Variables tab to change it: %s.", strings.Join(optional, ", "))
	}
	if len(result.Folders) > 0 {
		where := "<deploy-dir>/stacks/" + c.Stack + " on a paired host"
		if c.LocalFolder != "" {
			where = c.LocalFolder + " on Brine's own host, " + where
		}
		say("Keeps %s in the stack's own folder on the target: %s. A missing folder is made empty. Add each file the app reads, such as a config file, to the stack's files before you deploy.", strings.Join(result.Folders, ", "), where)
	}

	groups := []composeNotes{{}}
	at := map[string]int{"": 0}
	for _, note := range result.Notes {
		if note == dill.PodmanOnDocker {
			continue
		}
		file := ""
		if found := noteFile.FindStringSubmatch(note); found != nil {
			file, note = found[1], found[2]
			// A Quadlet service is named as its .container file.
			if c.Quadlet && !strings.Contains(file, ".") {
				file += ".container"
			}
		}
		i, seen := at[file]
		if !seen {
			i, at[file], groups = len(groups), len(groups), append(groups, composeNotes{File: file})
		}
		groups[i].Notes = append(groups[i].Notes, note)
	}
	say("Plan shows what will change. A converted stack file can behave differently from %s.", map[bool]string{true: "Quadlet", false: "Compose"}[c.Quadlet])
	groups[0].Notes = append(general, groups[0].Notes...)
	count := 0
	for _, g := range groups {
		count += len(g.Notes)
	}
	c.Groups, c.NotesTitle = groups, fmt.Sprintf("%d notes on the conversion", count)
	if count == 1 {
		c.NotesTitle = "1 note on the conversion"
	}
}
