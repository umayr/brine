package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func validateJSONFixture(raw string) error {
	var cfg DillConfig
	if err := decodeStrict([]byte(raw), &cfg); err != nil {
		return err
	}
	if err := validateDecodedShape([]byte(raw), &cfg); err != nil {
		return err
	}
	return ValidateRuntime(&cfg)
}

func TestCurrentSchemaJSONBoundaries(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, fields, want string }{
		{"command null element", `"command":[null]`, `command[0]`},
		{"dependsOn null element", `"dependsOn":[null]`, `dependsOn[0]`},
		{"capAdd null element", `"capAdd":[null]`, `capAdd[0]`},
		{"devices null element", `"devices":[null]`, `devices[0]`},
		{"environment null value", `"environment":{"X":null}`, `environment["X"]`},
		{"labels null value", `"labels":{"X":null}`, `labels["X"]`},
		{"port null element", `"ports":[null]`, `ports[0]`},
		{"mount null element", `"mounts":[null]`, `mounts[0]`},
		{"probe null element", `"healthcheck":{"test":["CMD",null]}`, `healthcheck.test[1]: null is not allowed`},
		{"image null", `"image":null`, `.image`},
		{"restart null", `"restart":null`, `.restart`},
		{"pull null", `"pullPolicy":null`, `.pullPolicy`},
		{"port target missing", `"ports":[{}]`, `target`},
		{"port target null", `"ports":[{"target":null}]`, `target`},
		{"port protocol null", `"ports":[{"target":80,"protocol":null}]`, `protocol`},
		{"port protocol empty", `"ports":[{"target":80,"protocol":""}]`, `invalid protocol`},
		{"port protocol explicit", `"ports":[{"target":80,"protocol":"tcp"}]`, ""},
		{"mount target missing", `"mounts":[{"type":"tmpfs"}]`, `target`},
		{"mount target null", `"mounts":[{"type":"tmpfs","target":null}]`, `target`},
		{"mount type missing", `"mounts":[{"target":"/x"}]`, `type`},
		{"mount type null", `"mounts":[{"target":"/x","type":null}]`, `type`},
		{"mount type empty", `"mounts":[{"target":"/x","type":""}]`, `invalid mount type`},
		{"mount type explicit", `"mounts":[{"target":"/x","type":"tmpfs"}]`, ""},
		{"mount readonly null", `"mounts":[{"type":"bind","source":"/h","target":"/x","readOnly":null}]`, `readOnly`},
		{"mount external removed", `"mounts":[{"type":"bind","source":"/h","target":"/x","externalVolume":true}]`, `externalVolume`},
		{"mount name removed", `"mounts":[{"type":"bind","source":"/h","target":"/x","name":"n"}]`, `name`},
		{"mount string form removed", `"mounts":["/h:/x"]`, `mount[0]`},
		{"port string form removed", `"ports":["80:80"]`, `port[0]`},
		{"mount root target", `"mounts":[{"type":"tmpfs","target":"/"}]`, `other than /`},
		{"mount relative target", `"mounts":[{"type":"tmpfs","target":"x"}]`, `absolute`},
		{"mount dotdot target", `"mounts":[{"type":"tmpfs","target":"/a/../b"}]`, `absolute`},
		{"mount duplicate target", `"mounts":[{"type":"tmpfs","target":"/x"},{"type":"bind","source":"/h","target":"/x"}]`, `duplicate target`},
		{"mount bind bad source", `"mounts":[{"type":"bind","source":"rel","target":"/x"}]`, `bind source`},
		{"mount bind relative source", `"mounts":[{"type":"bind","source":"./rel","target":"/x"},{"type":"bind","source":"../up","target":"/y"}]`, ""},
		{"mount bind trailing slash", `"mounts":[{"type":"bind","source":"/h/","target":"/x"}]`, `normalized`},
		{"mount bind volume field", `"mounts":[{"type":"bind","source":"/h","volume":"v","target":"/x"}]`, `volume`},
		{"mount volume source field", `"mounts":[{"type":"volume","volume":"v","source":"/h","target":"/x"}]`, `source`},
		{"mount volume undeclared", `"mounts":[{"type":"volume","volume":"v","target":"/x"}]`, `not declared`},
		{"mount tmpfs readonly", `"mounts":[{"type":"tmpfs","target":"/x","readOnly":true}]`, `readOnly`},
		{"port target range", `"ports":[{"target":65536}]`, `must be between`},
		{"port published range", `"ports":[{"target":80,"published":65536}]`, `must be between`},
		{"port dynamic published", `"ports":[{"target":80,"published":0}]`, ""},
		{"port hostIp needs published", `"ports":[{"target":80,"hostIp":"127.0.0.1"}]`, `hostIp requires published`},
		{"port hostIp invalid", `"ports":[{"target":80,"published":80,"hostIp":"nope"}]`, `invalid host IP`},
		{"port hostIp v6", `"ports":[{"target":80,"published":80,"hostIp":"::1"}]`, ""},
		{"probe string form removed", `"healthcheck":{"test":"true"}`, `healthcheck.test`},
		{"probe none", `"healthcheck":{"test":["NONE"]}`, ""},
		{"probe none extra", `"healthcheck":{"test":["NONE","x"]}`, `healthcheck test must be`},
		{"probe cmd empty", `"healthcheck":{"test":["CMD"]}`, `healthcheck test must be`},
		{"probe cmd empty exe", `"healthcheck":{"test":["CMD",""]}`, `healthcheck test must be`},
		{"probe shell blank", `"healthcheck":{"test":["CMD-SHELL"," "]}`, `healthcheck test must be`},
		{"probe shell extra", `"healthcheck":{"test":["CMD-SHELL","a","b"]}`, `healthcheck test must be`},
		{"probe unknown form", `"healthcheck":{"test":["EXEC","a"]}`, `healthcheck test must be`},
		{"probe retries zero", `"healthcheck":{"test":["NONE"],"retries":0}`, `at least 1`},
		{"probe interval too short", `"healthcheck":{"test":["NONE"],"interval":{"value":999,"unit":"us"}}`, `at least 1ms`},
		{"probe interval 1ms", `"healthcheck":{"test":["NONE"],"interval":{"value":1,"unit":"ms"}}`, ""},
		{"networkMode bridge", `"networkMode":"bridge"`, ""},
		{"networkMode container", `"networkMode":"container:x"`, `networkMode must be`},
		{"networkMode network", `"networkMode":"mynet"`, `networkMode must be`},
		{"dependsOn duplicate", `"dependsOn":["a","a"]`, `duplicate`},
		{"probe missing", `"healthcheck":{}`, `healthcheck.test`},
		{"probe null", `"healthcheck":{"test":null}`, `.healthcheck.test`},
		{"duration missing value", `"healthcheck":{"test":["CMD","x"],"interval":{"unit":"s"}}`, `value`},
		{"duration missing unit", `"healthcheck":{"test":["CMD","x"],"interval":{"value":1}}`, `unit`},
		{"duration null value", `"healthcheck":{"test":["CMD","x"],"interval":{"value":null,"unit":"s"}}`, `value`},
		{"duration null unit", `"healthcheck":{"test":["CMD","x"],"interval":{"value":1,"unit":null}}`, `unit`},
		{"wrong element type", `"command":[3]`, `command[0]`},
		{"snapshot host command removed", `"snapshot":{"host":"zfs","remove":false,"saveWhile":"stopped"}`, `host commands were removed from snapshot blocks; run the command in a container, with image and save`},
		{"optional nullable", `"command":null,"environment":null,"healthcheck":null,"containerName":null`, ""},
		{"nested optional nullable", `"ports":[{"target":80,"published":null,"hostIp":null}],"mounts":[{"type":"bind","target":"/x","source":"/h","volume":null}],"healthcheck":{"test":["CMD","true"],"interval":null,"retries":null}`, ""},
		{"omitted defaults", `"ports":[{"target":80}],"mounts":[{"type":"tmpfs","target":"/x"}]`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			image := `"image":"x",`
			if strings.HasPrefix(tt.fields, `"image":`) {
				image = ""
			}
			raw := fmt.Sprintf(`{"services":{"app":{%s%s}}}`, image, tt.fields)
			err := validateJSONFixture(raw)
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error=%v; want %q", err, tt.want)
			}
		})
	}
	for _, tc := range []struct{ raw, want string }{
		{`{"services":null}`, `services`}, {`{"engine":null,"services":{}}`, `engine`},
		{`{"services":{"app":null}}`, `app`},
		{`{"services":{"z":{"image":null},"a":{"image":null}}}`, `["a"].image`},
	} {
		if err := validateJSONFixture(tc.raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.raw, err)
		}
	}
}

func TestDurationJSONRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"value":-1,"unit":"ns"}`, false}, {`{"value":0,"unit":"ns"}`, true},
		{`{"value":9223372036854774784,"unit":"ns"}`, true},
		{`{"value":9223372036854775807,"unit":"ns"}`, true},
		{`{"value":9223372036854775808,"unit":"ns"}`, false},
		{`{"value":1e30,"unit":"h"}`, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			raw := json.RawMessage(tc.raw)
			_, err := ParsePklDuration(&raw)
			if (err == nil) != tc.valid {
				t.Fatalf("error = %v", err)
			}
		})
	}
}
