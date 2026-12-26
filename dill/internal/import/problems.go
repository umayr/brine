package importer

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxProblems bounds how many problems one conversion reports.
const MaxProblems = 100

// Problem is one thing in a Compose file that stops the conversion. Its text
// never holds a value from the file.
type Problem struct {
	Line    int    // from 1, or 0 when it has no place
	Service string // the service it is in, if it is in one
	Field   string // the Compose key it is in, if any
	Message string
	Advice  string // what to do instead
	// File is the env file the problem is in, and Line then counts in it. With
	// Quadlet it is the Quadlet file.
	File    string
	Quadlet bool
	// Needs is an env file that is named and whose contents were not given.
	Needs string

	node *yaml.Node
}

func (p *Problem) Error() string {
	if p.Quadlet {
		where := cmp.Or(p.File, "quadlet")
		if p.Line > 0 {
			where += fmt.Sprintf(" line %d", p.Line)
		}
		if p.Field != "" {
			where += " (" + p.Field + ")"
		}
		return where + ": " + p.Message
	}
	if p.File != "" {
		return fmt.Sprintf("env file %s line %d: %s", p.File, p.Line, p.Message)
	}
	if p.Line == 0 {
		return "compose: " + p.Message
	}
	return fmt.Sprintf("compose line %d: %s", p.Line, p.Message)
}

// Problems is every problem found in one Compose file, in line order.
type Problems []*Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.Error()
	}
	return strings.Join(lines, "\n")
}

func problem(n *yaml.Node, message string) error {
	p := &Problem{Message: message, node: n}
	if n != nil {
		p.Line = n.Line
	}
	return p
}

// collector gathers problems so that one conversion reports all it can find.
type collector struct{ found Problems }

func (c *collector) full() bool { return len(c.found) >= MaxProblems }

// add records err as a problem of a service and field.
func (c *collector) add(err error, service, field string, value *yaml.Node) {
	p, ok := err.(*Problem)
	if !ok {
		p = &Problem{Message: strings.TrimPrefix(err.Error(), "compose: ")}
	}
	p.Service, p.Field = service, field
	p.Advice = advice(p, value)
	if !c.full() {
		c.found = append(c.found, p)
	}
}

// each runs parse on the mapping n, and on a problem drops the smallest part of
// n that holds it and runs parse again, so later problems are found too. The
// result of a parse that needed a drop is never used to write a recipe: a
// recorded problem fails the conversion.
//
// With declarations, the entries of n are names that services refer to, so a bad
// declaration is emptied and its name kept. parse returns the last error.
func (c *collector) each(n *yaml.Node, service string, declarations *yaml.Node, parse func(*yaml.Node) error) {
	if n != nil && n.Kind == yaml.MappingNode {
		copied := *n
		copied.Content = slices.Clone(n.Content)
		n = &copied
	}
	for !c.full() {
		err := parse(n)
		if err == nil {
			return
		}
		p, _ := err.(*Problem)
		i := -1
		if p != nil && p.node != nil && n != nil && n.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(n.Content); j += 2 {
				if holds(n.Content[j], p.node) || holds(n.Content[j+1], p.node) {
					i = j
					break
				}
			}
		}
		if i < 0 {
			c.add(err, service, "", nil)
			return
		}
		key, value := n.Content[i], n.Content[i+1]
		c.add(err, service, key.Value, value)
		switch {
		case declarations != nil && holds(value, p.node) && !empty(value):
			n.Content[i+1] = declarations
		case declarations == nil && key.Value == "image":
			// A service has to have an image for its other fields to be read.
			if value.Value == placeholderImage {
				return
			}
			n.Content[i+1] = scalar(placeholderImage)
		default:
			if rest := without(value, p.node); declarations == nil && rest != nil {
				n.Content[i+1] = rest
			} else {
				n.Content = slices.Delete(n.Content, i, i+2)
			}
		}
	}
}

const placeholderImage = "missing"

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func empty(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && len(n.Content) == 0 || n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func holds(n, target *yaml.Node) bool {
	if n == target {
		return true
	}
	return slices.ContainsFunc(n.Content, func(child *yaml.Node) bool { return holds(child, target) })
}

// without returns a copy of the list or mapping n without the entry holding
// target, or nil when the problem is n itself or nothing would be left.
func without(n, target *yaml.Node) *yaml.Node {
	size := 1
	if n.Kind == yaml.MappingNode {
		size = 2
	} else if n.Kind != yaml.SequenceNode {
		return nil
	}
	for i := 0; i+size <= len(n.Content); i += size {
		entry := n.Content[i : i+size]
		if !slices.ContainsFunc(entry, func(child *yaml.Node) bool { return holds(child, target) }) {
			continue
		}
		if len(n.Content) == size {
			return nil
		}
		copied := *n
		copied.Content = slices.Delete(slices.Clone(n.Content), i, i+size)
		return &copied
	}
	return nil
}

// advice says what to do instead of what a problem found. value is what the
// Compose key holds.
func advice(p *Problem, value *yaml.Node) string {
	if strings.Contains(p.Message, "interpolation") && p.Field != "volumes" && p.Field != "ports" {
		return "Write the value out in the file. A variable cannot be read here."
	}
	unknown := strings.HasPrefix(p.Message, "unsupported ") && strings.HasSuffix(p.Message, " field")
	switch p.Field {
	case "build":
		return "Build the image and push it to a registry, then name it with image."
	case "env_file":
		if unknown {
			return "Move the lines to environment. Write a value as ${NAME} to set it on the Variables tab."
		}
		return "Name each file as a path, or as a mapping of path and required."
	case "secrets":
		return "Remove it. Afterwards, declare it in the recipe and grant it to its service; its value goes in a secret file."
	case "configs":
		return "Remove it. Use environment values, or add secret files to the recipe afterwards."
	case "extends", "include":
		return "Copy the settings into this file."
	case "links":
		return "Name a service of this file, or remove it."
	case "deploy":
		return "Make resources.limits match mem_limit and cpus, or remove one of them. Of resources.reservations.devices only NVIDIA GPUs are converted."
	case "gpus":
		return "Write all, or one entry with count or device_ids for NVIDIA GPUs. Give an AMD or Intel GPU with devices, such as /dev/dri."
	case "runtime":
		return "Remove it. For an NVIDIA GPU write gpus: all instead."
	case "ports":
		return `Write it as "HOST:CONTAINER", such as "8080:80". A variable may stand for a whole number or address.`
	case "volumes":
		if unknown {
			break
		}
		return mountAdvice(p.node, value)
	case "networks":
		return "Create the network on the engine yourself and declare it with external: true."
	case "network_mode":
		return "Use host, none or service: with a service in this file."
	case "depends_on":
		return "Name services in this file, each with a condition such as service_started."
	case "environment":
		return `Write each value as a string in quotes, such as "1000", or as KEY=value.`
	case "command", "entrypoint":
		return `Write it as a list, such as ["sh", "-c", "..."].`
	case "healthcheck":
		return "Use test with CMD or CMD-SHELL, or remove the healthcheck and add it to the recipe."
	case "security_opt":
		return "Remove it. Only no-new-privileges is supported."
	case "restart":
		return "Use no, always, unless-stopped or on-failure."
	case "image":
		return "Name an image that is already in a registry."
	}
	if unknown {
		return "Remove it from the file, and add it to the recipe afterwards if the recipe has a setting for it."
	}
	return "Change or remove it, then convert again."
}

func mountAdvice(at, value *yaml.Node) string {
	source := ""
	if value != nil && at != nil {
		for _, item := range value.Content {
			if !holds(item, at) {
				continue
			}
			source = item.Value
			for i := 0; i+1 < len(item.Content); i += 2 {
				if item.Content[i].Value == "source" {
					source = item.Content[i+1].Value
				}
			}
		}
	}
	host, _, pair := strings.Cut(source, ":")
	switch {
	case strings.HasPrefix(host, "~") || strings.HasPrefix(host, "."):
		return "Write the full path on the target, such as /srv/app/data."
	case strings.Contains(source, "$"):
		return "Start the source with / or ./ or make the whole path one variable. The part in the container is written out."
	case source != "" && !pair && strings.HasPrefix(source, "/"):
		return "Name the volume and declare it under the top-level volumes."
	}
	return "Use /full/path:/in/container or volume-name:/in/container, with the volume declared."
}
