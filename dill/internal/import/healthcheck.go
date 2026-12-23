package importer

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"gopkg.in/yaml.v3"
)

// An image-only probe cannot be verified by an offline importer. Only accept
// explicit tests and options whose meaning survives a round trip through Dill.
type importedHealthcheck struct {
	disabled, ignored              bool // ignored: other settings were given too
	test                           []string
	interval, timeout, startPeriod time.Duration
	retries                        *int
}

func parseHealthcheck(n *yaml.Node) (*importedHealthcheck, error) {
	if n == nil {
		return nil, nil
	}
	opts, err := mapping(n, "healthcheck", "test", "interval", "timeout", "start_period", "retries", "disable")
	if err != nil {
		return nil, err
	}
	h := &importedHealthcheck{}
	test := opts["test"]
	if d := opts["disable"]; d != nil {
		if d.Tag != "!!bool" {
			return nil, problem(d, "healthcheck.disable must be true or false")
		}
		var disable bool
		if d.Decode(&disable) != nil {
			return nil, problem(d, "healthcheck.disable must be true or false")
		}
		if disable {
			return &importedHealthcheck{disabled: true, ignored: len(opts) > 1}, nil
		}
		// false alone leaves the image's own health check.
		if len(opts) == 1 {
			return nil, nil
		}
	}
	if test != nil && test.Kind == yaml.SequenceNode && len(test.Content) == 1 && test.Content[0].Value == "NONE" {
		return &importedHealthcheck{disabled: true, ignored: len(opts) > 1 && opts["disable"] == nil}, nil
	}
	if test == nil {
		return nil, problem(n, "healthcheck requires an explicit test")
	}
	if test.Kind == yaml.SequenceNode {
		for _, arg := range test.Content {
			s, err := interpolated(arg, "healthcheck argument")
			if err != nil {
				return nil, err
			}
			h.test = append(h.test, s)
		}
	} else {
		s, err := interpolated(test, "healthcheck command")
		if err != nil {
			return nil, err
		}
		h.test = []string{"CMD-SHELL", s}
	}
	if len(h.test) < 2 || h.test[1] == "" || !(h.test[0] == "CMD" || (h.test[0] == "CMD-SHELL" && len(h.test) == 2)) {
		return nil, problem(test, "expected an enabled CMD or CMD-SHELL healthcheck")
	}
	for _, field := range []struct {
		key  string
		dest *time.Duration
	}{{"interval", &h.interval}, {"timeout", &h.timeout}, {"start_period", &h.startPeriod}} {
		if node := opts[field.key]; node != nil {
			s, err := literal(node, "healthcheck duration")
			if err != nil {
				return nil, err
			}
			d, err := time.ParseDuration(s)
			if err != nil || d <= 0 {
				return nil, problem(node, "expected a positive healthcheck duration")
			}
			*field.dest = d
		}
	}
	if node := opts["retries"]; node != nil {
		v, err := strconv.ParseInt(node.Value, 10, 32)
		if node.Tag != "!!int" || err != nil || v <= 0 || strconv.FormatInt(v, 10) != node.Value {
			return nil, problem(node, "expected positive decimal healthcheck retries")
		}
		count := int(v)
		h.retries = &count
	}
	return h, nil
}

func (h *importedHealthcheck) runtimeConfig() *config.HealthCheck {
	if h == nil {
		return nil
	}
	if h.disabled {
		return &config.HealthCheck{Test: json.RawMessage(`["NONE"]`)}
	}
	test, _ := json.Marshal(samples(h.test))
	duration := func(d time.Duration) *json.RawMessage {
		if d == 0 {
			return nil
		}
		raw := json.RawMessage(fmt.Sprintf(`{"value":%d,"unit":"ns"}`, d))
		return &raw
	}
	return &config.HealthCheck{Test: test, Interval: duration(h.interval), Timeout: duration(h.timeout), StartPeriod: duration(h.startPeriod), Retries: h.retries}
}

func (h *importedHealthcheck) render(b *strings.Builder, service string) {
	if h == nil {
		return
	}
	if h.disabled {
		if h.ignored {
			writeComment(b, "      ", "%s: the health check is off, so its other settings are left out.", service)
		}
		b.WriteString("      healthcheck {\n        test = new NoTest {}\n      }\n")
		return
	}
	b.WriteString("      healthcheck {\n")
	switch h.test[0] {
	case "CMD-SHELL":
		fmt.Fprintf(b, "        test = new ShellTest { script = %s }\n", pklValue(h.test[1]))
	default:
		b.WriteString("        test = new ExecTest { argv { ")
		for i, arg := range h.test[1:] {
			if i > 0 {
				b.WriteString("; ")
			}
			b.WriteString(pklValue(arg))
		}
		b.WriteString(" } }\n")
	}
	if h.interval != 0 {
		fmt.Fprintf(b, "        interval = %s\n", pklDuration(h.interval))
	}
	if h.timeout != 0 {
		fmt.Fprintf(b, "        timeout = %s\n", pklDuration(h.timeout))
	}
	if h.startPeriod != 0 {
		fmt.Fprintf(b, "        startPeriod = %s\n", pklDuration(h.startPeriod))
	}
	if h.retries != nil {
		fmt.Fprintf(b, "        retries = %d\n", *h.retries)
	}
	b.WriteString("      }\n")
}

// pklDuration writes d as a person would: in the largest unit it is whole in.
func pklDuration(d time.Duration) string {
	for _, u := range []struct {
		size time.Duration
		name string
	}{{time.Hour, "h"}, {time.Minute, "min"}, {time.Second, "s"}, {time.Millisecond, "ms"}, {time.Microsecond, "us"}} {
		if d%u.size == 0 {
			return fmt.Sprintf("%d.%s", d/u.size, u.name)
		}
	}
	return fmt.Sprintf("%d.ns", d)
}
