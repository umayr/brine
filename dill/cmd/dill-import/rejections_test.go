package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// Compose inputs Dill cannot represent faithfully. Each must fail with exit 2,
// write nothing to stdout, and name the key and the line of the offending node.
func TestImportRejectsUnrepresentableSemantics(t *testing.T) {
	const vpn = "services:\n  vpn: {image: v}\n"
	for _, tc := range []struct {
		name, input string
		line        int
		key         string
	}{
		// Network namespaces (VPN sidecars).
		{"namespace of a container outside the project", vpn + "  app:\n    image: a\n    network_mode: container:other\n", 5, "network_mode"},
		{"namespace of an undeclared service", vpn + "  app:\n    image: a\n    network_mode: service:nope\n", 5, "network_mode"},
		{"namespace of itself", "services:\n  app:\n    image: a\n    network_mode: service:app\n", 4, "network_mode"},
		{"namespace owner that is itself a consumer", vpn + "  mid:\n    image: m\n    network_mode: service:vpn\n  app:\n    image: a\n    network_mode: service:mid\n", 8, "network_mode"},
		{"namespace owner using host networking", "services:\n  vpn: {image: v, network_mode: host}\n  app:\n    image: a\n    network_mode: service:vpn\n", 5, "network_mode"},
		{"namespace owner that is privileged", "services:\n  vpn: {image: v, privileged: true}\n  app:\n    image: a\n    network_mode: service:vpn\n", 5, "network_mode"},
		{"consumer that publishes ports", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    ports: ['80:80']\n", 6, "ports"},
		{"consumer that declares networks", "services:\n  vpn: {image: v}\n  app:\n    image: a\n    network_mode: service:vpn\n    networks: [default]\n", 6, "networks"},
		{"consumer that sets a hostname", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    hostname: web\n", 6, "hostname"},
		{"consumer that sets dns", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    dns: [1.1.1.1]\n", 6, "dns"},
		{"consumer that waits for the owner to exit", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    depends_on:\n      vpn: {condition: service_completed_successfully}\n", 7, "prerequisite"},
		{"consumer with an optional owner", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    depends_on:\n      vpn: {condition: service_started, required: false}\n", 7, "prerequisite"},
		{"consumer that sets extra_hosts", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    extra_hosts: ['db:10.0.0.1']\n", 6, "extra_hosts"},
		{"consumer that is privileged", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    privileged: true\n", 5, "network_mode"},
		{"consumer with a dangerous capability", vpn + "  app:\n    image: a\n    network_mode: service:vpn\n    cap_add: [SYS_ADMIN]\n", 5, "network_mode"},
		// One-shot jobs and dependency semantics.
		{"completion gate on a restarting service", "services:\n  job: {image: j, restart: always}\n  app:\n    image: a\n    depends_on:\n      job: {condition: service_completed_successfully}\n", 6, "restart"},
		{"completion gate on a retrying service", "services:\n  job: {image: j, restart: 'on-failure:3'}\n  app:\n    image: a\n    depends_on:\n      job: {condition: service_completed_successfully}\n", 6, "restart"},
		{"dependency on an undeclared service", "services:\n  app:\n    image: a\n    depends_on: [nope]\n", 4, "depends_on"},
		{"dependency on itself", "services:\n  app:\n    image: a\n    depends_on: [app]\n", 4, "depends_on"},
		{"unknown dependency condition", "services:\n  db: {image: d}\n  app:\n    image: a\n    depends_on:\n      db: {condition: service_exited}\n", 6, "condition"},
		{"unknown deploy field", "services:\n  app:\n    image: a\n    deploy: {jobs: 1}\n", 4, "unsupported deploy field"},
		{"hook of a service", "services:\n  app:\n    image: a\n    pre_stop: [{command: save}]\n", 4, "unsupported service field"},
		// Entrypoint and command.
		{"entrypoint reset with an empty string", "services:\n  app:\n    image: a\n    entrypoint: \"\"\n", 4, "entrypoint"},
		{"entrypoint of spaces", "services:\n  app:\n    image: a\n    entrypoint: \"  \"\n", 4, "entrypoint must not be empty"},
		{"entrypoint reset with an empty list", "services:\n  app:\n    image: a\n    entrypoint: []\n", 4, "entrypoint"},
		{"entrypoint reset with null", "services:\n  app:\n    image: a\n    entrypoint: null\n", 4, "entrypoint"},
		{"entrypoint with an empty executable", "services:\n  app:\n    image: a\n    entrypoint: ['', run]\n", 4, "first argument"},
		{"command reset with an empty string", "services:\n  app:\n    image: a\n    command: \"\"\n", 4, "command"},
		{"command reset with an empty list", "services:\n  app:\n    image: a\n    command: []\n", 4, "command"},
		{"shell-form command with an operator", "services:\n  app:\n    image: a\n    command: echo a && echo b\n", 4, "command"},
		{"shell-form command with an unquoted variable", "services:\n  app:\n    image: a\n    command: sleep ${DELAY}\n", 4, "command"},
		{"shell-form command with unbalanced quotes", "services:\n  app:\n    image: a\n    command: echo 'a\n", 4, "command"},
		{"non-string command argument", "services:\n  app:\n    image: a\n    command: [sleep, 5]\n", 4, "arguments"},
		{"pid of another service", "services:\n  app:\n    image: a\n    pid: service:db\n", 4, "pid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := run([]string{"compose", "--schema", "./dill.pkl", "-"}, strings.NewReader(tc.input), &out, &stderr)
			if code != 2 || out.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
			}
			msg := stderr.String()
			if !strings.Contains(msg, fmt.Sprintf("compose line %d:", tc.line)) || !strings.Contains(msg, tc.key) {
				t.Fatalf("want line %d naming %q, got %q", tc.line, tc.key, msg)
			}
		})
	}
}

// The representable neighbours of the rejections above: the line between
// them is part of the contract.
func TestImportAcceptsRepresentableNeighbours(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"VPN sidecar namespace", "services:\n  vpn: {image: v, cap_add: [NET_ADMIN], ports: ['8080:80']}\n  app: {image: a, network_mode: 'service:vpn'}\n", `network { service = "vpn" }`},
		{"namespace consumer waiting for a healthy owner", "services:\n  vpn: {image: v, healthcheck: {test: [CMD, 'true']}}\n  app:\n    image: a\n    network_mode: service:vpn\n    depends_on:\n      vpn: {condition: service_healthy}\n", `network { service = "vpn" }`},
		{"extra_hosts on the namespace owner", "services:\n  vpn: {image: v, extra_hosts: ['db:10.0.0.1']}\n  app: {image: a, network_mode: 'service:vpn', cap_add: [NET_ADMIN]}\n", `network { service = "vpn" }`},
		{"completion gate on a one-shot job", "services:\n  job: {image: j, restart: 'no'}\n  app:\n    image: a\n    depends_on:\n      job: {condition: service_completed_successfully}\n", "completed"},
		{"completion gate on a job with the Compose default restart", "services:\n  job: {image: j}\n  app:\n    image: a\n    depends_on:\n      job: {condition: service_completed_successfully}\n", "completed"},
		{"optional dependency", "services:\n  db: {image: d}\n  app:\n    image: a\n    depends_on:\n      db: {condition: service_started, required: false}\n", "required = false"},
		{"entrypoint without a command", "services:\n  app: {image: a, entrypoint: [run]}\n", `entrypoint { "run" }`},
		{"service of a profile", "services:\n  app: {image: a, profiles: [debug]}\n", "app: profiles on line 2 is left out"},
		{"shell-form entrypoint", "services:\n  app: {image: a, entrypoint: /bin/sh -c run}\n", `entrypoint { "/bin/sh"; "-c"; "run" }`},
		{"shell-form command", "services:\n  app: {image: a, command: echo 'a b'}\n", `"a b"`},
		{"quoted variable in a shell-form command", "services:\n  app: {image: a, command: 'sleep \"${DELAY}\"'}\n", `dill.required("DELAY")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := run([]string{"compose", "--schema", "./dill.pkl", "-"}, strings.NewReader(tc.input), &out, &stderr)
			if code != 0 || stderr.Len() != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("code=%d stderr=%q want %q in:\n%s", code, stderr.String(), tc.want, out.String())
			}
		})
	}
}
