package importer

import (
	"cmp"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// maxPortRange is how many ports one range may stand for: the recipe names each.
const maxPortRange = 100

// portSpec is one port of a service. Its numbers and address may read variables.
// Without a published port the engine picks one, as with Compose.
type portSpec struct{ host, published, target, protocol string }

// parsePorts reads an entry of ports: a number, [[host_ip:]published:]target
// with an optional /protocol, or a mapping. A range gives a port for each.
func parsePorts(n *yaml.Node) ([]portSpec, error) {
	p, err := portFields(n)
	if err != nil {
		return nil, err
	}
	// A default that holds a separator would change how Compose splits the port.
	if _, splits := variablesOf(p.host+p.published+p.target, ":/"); splits {
		return nil, problem(n, "a variable must stand for a whole port number or address")
	}
	targets, ok := portRange(p.target)
	published, okPublished := portRange(p.published)
	switch {
	case !ok || p.published != "" && !okPublished:
		return nil, problem(n, "a port must be a number from 1 to 65535, or a range")
	case len(targets) > maxPortRange || len(published) > maxPortRange:
		return nil, problem(n, fmt.Sprintf("a range of more than %d ports is not converted", maxPortRange))
	case p.published != "" && len(published) != len(targets):
		return nil, problem(n, "a range of host ports needs as many container ports")
	case p.protocol != "tcp" && p.protocol != "udp":
		return nil, problem(n, "a port's protocol must be tcp or udp")
	case p.host != "" && !hasVariable(p.host) && (net.ParseIP(p.host) == nil || net.ParseIP(p.host).To4() == nil):
		return nil, problem(n, "a port's host address must be an IPv4 address")
	}
	out := make([]portSpec, len(targets))
	for i, target := range targets {
		out[i] = portSpec{host: p.host, target: target, protocol: p.protocol}
		if p.published != "" {
			out[i].published = published[i]
		}
	}
	return out, nil
}

func portFields(n *yaml.Node) (portSpec, error) {
	if n.Kind == yaml.MappingNode {
		// The others do nothing outside Swarm, or are for people.
		m, err := mapping(n, "port", "target", "published", "host_ip", "protocol", "mode", "name", "app_protocol")
		if err != nil {
			return portSpec{}, err
		}
		var p portSpec
		for key, into := range map[string]*string{"target": &p.target, "published": &p.published, "host_ip": &p.host, "protocol": &p.protocol} {
			if v := m[key]; v != nil {
				if *into, err = portText(v); err != nil {
					return p, err
				}
			}
		}
		if p.target == "" {
			return p, problem(n, "a port needs a target")
		}
		p.protocol = cmp.Or(p.protocol, "tcp")
		return p, nil
	}
	value, err := portText(n)
	if err != nil {
		return portSpec{}, err
	}
	p := portSpec{protocol: "tcp"}
	parts := splitOutsideBraces(value, '/')
	if len(parts) == 2 {
		p.protocol = parts[1]
	}
	numbers := splitOutsideBraces(parts[0], ':')
	if len(parts) > 2 || len(numbers) > 3 {
		return p, problem(n, "unsupported port mapping")
	}
	p.target = numbers[len(numbers)-1]
	if len(numbers) > 1 {
		p.published = numbers[len(numbers)-2]
	}
	if len(numbers) == 3 {
		p.host = numbers[0]
	}
	return p, nil
}

// portText is a scalar of a port, which YAML may read as a number.
func portText(n *yaml.Node) (string, error) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!int" {
		return n.Value, nil
	}
	return interpolated(n, "port")
}

// portRange is the numbers of N or N-M, or a variable alone. It stops one past
// maxPortRange.
func portRange(s string) ([]string, bool) {
	if hasVariable(s) {
		// A variable that stands for a part of the number is checked by the recipe.
		return []string{s}, !slices.ContainsFunc(mustParse(s), func(p tmplPart) bool { return strings.Trim(p.lit, "0123456789") != "" })
	}
	from, to, ranged := strings.Cut(s, "-")
	if !ranged {
		to = from
	}
	first, err := strconv.Atoi(from)
	last, errLast := strconv.Atoi(to)
	if err != nil || errLast != nil || first < 1 || last > 65535 || last < first || strconv.Itoa(first) != from || strconv.Itoa(last) != to {
		return nil, false
	}
	var out []string
	for n := first; n <= last && len(out) <= maxPortRange; n++ {
		out = append(out, strconv.Itoa(n))
	}
	return out, true
}

// object is a port without variables as Dill checks it.
func (p portSpec) object() config.Port {
	port := config.Port{Protocol: p.protocol}
	port.Target, _ = strconv.Atoi(p.target)
	published, _ := strconv.Atoi(p.published)
	port.Published = &published
	if p.host != "" {
		port.HostIP = &p.host
	}
	return port
}

func (p portSpec) variable() bool {
	return slices.ContainsFunc([]string{p.host, p.published, p.target}, hasVariable)
}

// line is the entry of a port, under a name to change it by.
func (p portSpec) line(r *recipe, name string) line {
	out := short(key(name), set("target", r.number(p.target)), set("published", r.number(p.published)))
	switch {
	case hasVariable(p.host):
		out.body = append(out.body, set("hostIp", r.address(p.host)))
	case p.host != "":
		out.body = append(out.body, setString("hostIp", p.host))
	}
	if p.protocol != "tcp" {
		out.body = append(out.body, setString("protocol", p.protocol))
	}
	return out
}

// portWords names ports by what their number in the container is used for.
var portWords = map[string]string{
	"22": "ssh", "25": "smtp", "53": "dns", "67": "dhcp", "80": "web", "123": "ntp", "143": "imap", "443": "https",
	"445": "smb", "587": "submission", "993": "imaps", "1883": "mqtt", "3306": "mysql", "5432": "postgres",
	"5672": "amqp", "6379": "redis", "6881": "torrent", "853": "dns-tls", "8443": "https", "8883": "mqtts",
	"9443": "https", "22000": "sync", "27017": "mongodb", "51413": "torrent", "51820": "wireguard",
}

// webNumbers are the usual ports of a web page, the likeliest first.
var webNumbers = []string{"80", "8080", "8000", "3000", "5000", "9000"}

// webPort is the port that most likely is the service's web page, or -1: one of
// webNumbers, else the first TCP port from 8000 to 8999 with no other use, else
// the only one with none.
func webPort(ports []portSpec) int {
	unused := func(p portSpec) bool { return p.protocol == "tcp" && portWords[p.target] == "" }
	for _, number := range webNumbers {
		if i := slices.IndexFunc(ports, func(p portSpec) bool { return p.protocol == "tcp" && p.target == number }); i >= 0 {
			return i
		}
	}
	if i := slices.IndexFunc(ports, func(p portSpec) bool { return unused(p) && len(p.target) == 4 && p.target[0] == '8' }); i >= 0 {
		return i
	}
	only := slices.IndexFunc(ports, unused)
	if slices.ContainsFunc(ports, func(p portSpec) bool { return unused(p) && p.target != ports[only].target }) {
		return -1
	}
	return only
}

// portNames names each port of a service: web for its web page, else a word for
// what the number is used for. The names depend only on the ports and their
// order.
func portNames(ports []portSpec) []string {
	web, used := webPort(ports), map[string]bool{}
	names := make([]string, len(ports))
	for i, p := range ports {
		word := portWords[p.target]
		switch {
		case web >= 0 && p.protocol == "tcp" && p.target == ports[web].target:
			word = "web"
		case word == "" && hasVariable(p.target):
			word = "port"
		case word == "":
			word = "port-" + p.target
		}
		if p.protocol == "udp" && slices.ContainsFunc(ports, func(o portSpec) bool { return o.protocol == "tcp" && o.target == p.target }) {
			word += "-udp"
		}
		name := word
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%s-%d", word, n)
		}
		used[name], names[i] = true, name
	}
	return names
}

// plainNumber is whether s is a whole number as Pkl and Compose write it.
func plainNumber(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0 && strconv.Itoa(n) == s
}
