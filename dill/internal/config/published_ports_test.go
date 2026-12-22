package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func portSvc(t *testing.T, ports ...string) *Service {
	t.Helper()
	svc := &Service{}
	for _, p := range ports {
		svc.Ports = append(svc.Ports, json.RawMessage(p))
	}
	return svc
}

func port(published int, protocol, hostIP string) string {
	s := fmt.Sprintf(`{"target":80,"published":%d,"protocol":%q`, published, protocol)
	if hostIP != "" {
		s += fmt.Sprintf(`,"hostIp":%q`, hostIP)
	}
	return s + "}"
}

func TestValidatePublishedPorts(t *testing.T) {
	cases := []struct {
		name, a, b string
		conflict   bool
	}{
		{"same port and protocol", port(8080, "tcp", ""), port(8080, "tcp", ""), true},
		{"different protocols", port(8080, "tcp", ""), port(8080, "udp", ""), false},
		{"different ports", port(8080, "tcp", ""), port(8081, "tcp", ""), false},
		{"specific versus unset", port(8080, "tcp", "127.0.0.1"), port(8080, "tcp", ""), true},
		{"specific versus 0.0.0.0", port(8080, "tcp", "10.0.0.1"), port(8080, "tcp", "0.0.0.0"), true},
		{"specific versus ::", port(8080, "tcp", "::"), port(8080, "tcp", "127.0.0.1"), true},
		{"two specific IPs", port(8080, "tcp", "127.0.0.1"), port(8080, "tcp", "10.0.0.1"), false},
		{"same specific IP", port(8080, "tcp", "::1"), port(8080, "tcp", "0:0:0:0:0:0:0:1"), true},
		{"dynamic ports", port(0, "tcp", ""), port(0, "tcp", ""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			services := map[string]*Service{"web": portSvc(t, c.a), "api": portSvc(t, c.b)}
			err := validatePublishedPorts(services)
			if !c.conflict {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), `"api" and "web"`) || !strings.Contains(err.Error(), "8080/tcp") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestValidatePublishedPortsSameServiceAndContainerOnly(t *testing.T) {
	services := map[string]*Service{
		"a": portSvc(t, port(8080, "tcp", ""), port(8080, "tcp", "127.0.0.1")),
		"b": portSvc(t, `{"target":8080,"protocol":"tcp"}`),
	}
	if err := validatePublishedPorts(services); err != nil {
		t.Fatal(err)
	}
}
