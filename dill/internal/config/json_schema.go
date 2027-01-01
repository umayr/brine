package config

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
)

func sortedJSONKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Nullable fields mirror the current dill.pkl, independently of Go zero values.
func nullableSchemaField(t reflect.Type, name string) bool {
	switch t {
	case reflect.TypeFor[DillConfig]():
		return name == "name"
	case reflect.TypeFor[Service]():
		return name != "image" && name != "restart" && name != "pullPolicy" && name != "secrets"
	case reflect.TypeFor[VolumeDeclaration]():
		return name != "ownership"
	case reflect.TypeFor[Job]():
		return name == "image" || name == "runIn" || name == "user" || name == "environment" || name == "volumes" || name == "mounts" || name == "dependsOn" || name == "afterJobs" || name == "capDrop" || name == "timeout" || name == "entrypoint" ||
			name == "networks" || name == "extraHosts" || name == "memLimit" || name == "cpus" || name == "pidsLimit" || name == "devices" || name == "init" || name == "logging" || name == "schedule"
	case reflect.TypeFor[Schedule]():
		return true
	case reflect.TypeFor[NetworkDeclaration]():
		return name == "engineName" || name == "driver" || name == "parent" || name == "mode" || name == "ipv4" || name == "ipv6"
	case reflect.TypeFor[NetworkAttachment]():
		return name == "ipv4Address" || name == "ipv6Address" || name == "macAddress"
	case reflect.TypeFor[Subnet]():
		return name == "ipRange"
	case reflect.TypeFor[Port]():
		return name == "published" || name == "hostIp"
	case reflect.TypeFor[Mount]():
		return name == "volume" || name == "source" || name == "size" || name == "mode" || name == "expect" || name == "owner"
	case reflect.TypeFor[Logging]():
		return name != "driver"
	case reflect.TypeFor[HealthCheck]():
		return name != "test"
	}
	return false
}

func requireJSONFields(raw json.RawMessage, fields ...string) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if m == nil {
		return fmt.Errorf("expected object")
	}
	for _, field := range fields {
		if _, ok := m[field]; !ok {
			return fmt.Errorf("%s: required value is missing", field)
		}
	}
	return nil
}
