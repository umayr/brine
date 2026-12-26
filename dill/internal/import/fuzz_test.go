package importer

import (
	"bytes"
	"testing"
)

// A Compose file from anywhere is converted or refused, never a crash.
func FuzzConvert(f *testing.F) {
	for _, s := range []string{
		"services:\n  web:\n    image: nginx\n    ports: ['8080:80']\n",
		"services:\n  a: &a\n    image: x\n    environment: [K=${V:-d}]\n  b: *a\n",
		"services:\n  web:\n    image: x\n    command: sh -c 'a \"b'\n    healthcheck: {test: [CMD-SHELL, x], interval: 1m}\n    deploy: {resources: {limits: {memory: 1g}}}\n",
		"services:\n  web:\n    image: x\n    volumes: ['./a:/a:ro', {type: volume, source: v, target: /v}]\nvolumes: {v: }\nnetworks: {n: }\n",
		"services: {web: }", "[]", "",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, compose []byte) {
		_, _ = ConvertWithOptions(bytes.NewReader(compose), "package://example.invalid/dill@0.0.0#/dill.pkl", Options{})
	})
}
