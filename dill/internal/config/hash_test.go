package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func volumeService(decl VolumeDeclaration) *Service {
	return &Service{
		Image:           "app:latest",
		BaseDir:         "/tmp",
		DeclaredVolumes: map[string]VolumeDeclaration{"data": decl},
		Mounts:          []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"data","target":"/data"}`)},
	}
}

func TestServiceConfigHash_stackScopesVolumes(t *testing.T) {
	t.Parallel()
	svc := volumeService(VolumeDeclaration{Ownership: VolumeManaged})

	a, err := ServiceConfigHash("stack-a", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ServiceConfigHash("stack-b", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("hash did not change with the stack name: %s", a)
	}
}

func TestServiceConfigHash_externalVolumeIsStable(t *testing.T) {
	t.Parallel()
	svc := volumeService(VolumeDeclaration{Ownership: VolumeExternal, Name: "shared"})

	a, err := ServiceConfigHash("stack-a", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ServiceConfigHash("stack-b", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("external volume hash should not depend on the stack name")
	}
}

func TestServiceConfigHash_explicitNameIsStable(t *testing.T) {
	t.Parallel()
	svc := volumeService(VolumeDeclaration{Ownership: VolumeManaged, Name: "custom"})

	a, _ := ServiceConfigHash("stack-a", "web", svc)
	b, _ := ServiceConfigHash("stack-b", "web", svc)
	if a != b {
		t.Fatal("explicit volume name hash should not depend on the stack name")
	}
}

// The expected values were computed on the commit before the strict object
// schema, from the string forms of the same service (ports "127.0.0.1:5432:5432",
// "8080:80/udp", "9000", "0:7000", "53:53/sctp"; mounts "pg:/var/lib/postgresql/data",
// "shared:/shared:ro", "named:/named", "/srv/conf:/conf:ro", "./init:/init" and a
// tmpfs object; a string-entry dependency list). The object forms must hash
// identically.
func TestServiceConfigHashStableAcrossSchemaForms(t *testing.T) {
	t.Parallel()
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	retries := 3
	interval := raw(`{"value":10,"unit":"s"}`)
	svc := func(test string, full bool) *Service {
		s := &Service{
			Image: "postgres:16", BaseDir: "/base",
			DeclaredVolumes: map[string]VolumeDeclaration{
				"pg":     {Ownership: VolumeManaged},
				"shared": {Ownership: VolumeExternal, Name: "ext-shared"},
				"named":  {Ownership: VolumeManaged, Name: "fixed-name"},
			},
			Ports: []json.RawMessage{
				raw(`{"target":5432,"published":5432,"protocol":"tcp","hostIp":"127.0.0.1"}`),
				raw(`{"target":80,"published":8080,"protocol":"udp"}`),
				raw(`{"target":9000}`),
				raw(`{"target":7000,"published":0}`),
				raw(`{"target":53,"published":53,"protocol":"sctp"}`),
			},
			Mounts: []json.RawMessage{
				raw(`{"type":"volume","volume":"pg","target":"/var/lib/postgresql/data","readOnly":false}`),
				raw(`{"type":"volume","volume":"shared","target":"/shared","readOnly":true}`),
				raw(`{"type":"volume","volume":"named","target":"/named"}`),
				raw(`{"type":"bind","source":"/srv/conf","target":"/conf","readOnly":true}`),
				raw(`{"type":"bind","source":"./init","target":"/init"}`),
				raw(`{"type":"tmpfs","target":"/tmp"}`),
			},
			HealthCheck: &HealthCheck{Test: raw(test)},
			DependsOn:   []string{"a", "b", "c"},
			NetworkMode: "bridge",
		}
		if full {
			s.HealthCheck.Interval, s.HealthCheck.Retries = &interval, &retries
		}
		return s
	}
	for _, tc := range []struct {
		name, test, want string
		conditions       map[string]DependencyCondition
		policies         map[string]DependencyPolicy
	}{
		{"shell with conditions", `["CMD-SHELL","pg_isready"]`, "43b7f73b7bac0d09231b7cc034e5c3bbceb340cf0b8709133289fcfc3e5f44f5",
			map[string]DependencyCondition{"b": Started, "c": Healthy}, map[string]DependencyPolicy{"c": {OnReplace: "restart"}}},
		// "ready" is the empty condition, exactly like a string dependsOn entry.
		{"ready dependencies", `["CMD-SHELL","pg_isready"]`, "f601a5f13d1fdd33726f4058945665b5a2f6ccd3b52406888ccfdcb557e5025f", nil, nil},
		{"none", `["NONE"]`, "83c25d4b1f1fc7562d39e1144513d2e358a903d8c72926e2e52975a0eb2f0555",
			map[string]DependencyCondition{"b": Started, "c": Healthy}, map[string]DependencyPolicy{"c": {OnReplace: "restart"}}},
		{"exec", `["CMD","pg_isready","-U","app"]`, "f8bf0336f6178d4ca10267dca41bfb12d9adb8e298d53290d12235d203522953",
			map[string]DependencyCondition{"b": Started, "c": Healthy}, map[string]DependencyPolicy{"c": {OnReplace: "restart"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := svc(tc.test, strings.HasPrefix(tc.name, "shell") || strings.HasPrefix(tc.name, "ready"))
			s.Conditions, s.Policies = tc.conditions, tc.policies
			got, err := ServiceConfigHash("stk", "db", s)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("hash = %s, want %s", got, tc.want)
			}
		})
	}
}
